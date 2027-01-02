package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ai-workkit/review-bot/policy"
	"github.com/ai-workkit/review-bot/verify"
)

const localEmail = "t@example.invalid"

// localCase는 base에서 갈라진 브랜치의 커밋 하나와 local start의 출력 폴더다.
type localCase struct {
	t       *testing.T
	repo    fixtureRepo
	botDir  string
	out     string
	extra   []string
	baseRev string
}

// newLocalCase의 저장소는 main에서 갈라진 work 브랜치가 a.go를 더한 것이다. main의 규칙은 work와 다르다.
func newLocalCase(t *testing.T) *localCase {
	t.Helper()
	dir, _ := fixture(t, "local", func(dir string) bool {
		r := initRepo(t, filepath.Join(dir, "repo"))
		r.git("config", "user.email", localEmail)
		r.git("checkout", "-q", "-b", "main")
		r.commit(map[string]string{"AGENTS.md": "base rule\n"})
		r.git("checkout", "-q", "-b", "work")
		r.commit(map[string]string{"a.go": verifyHead})
		return true
	})
	return &localCase{
		t: t, repo: fixtureRepo{t: t, dir: filepath.Join(dir, "repo")}, botDir: "../..",
		out: filepath.Join(t.TempDir(), "review"), baseRev: "main",
	}
}

type localRun struct {
	code           int
	stdout, stderr string
}

func (c *localCase) exec(args ...string) localRun {
	c.t.Helper()
	code, stdout, stderr := exec(c.t, append([]string{"local"}, args...)...)
	return localRun{code, stdout, stderr}
}

func (c *localCase) start() localRun {
	c.t.Helper()
	return c.exec(append([]string{
		"start", "--bot-dir", c.botDir, "--repo-dir", c.repo.dir, "--base", c.baseRev, "--data-scope", "internal", "--out", c.out,
	}, c.extra...)...)
}

func (c *localCase) step(name string) localRun {
	c.t.Helper()
	return c.exec(name, "--bot-dir", c.botDir, "--repo-dir", c.repo.dir, "--dir", c.out)
}

func (r localRun) ok(t *testing.T) localRun {
	t.Helper()
	if r.code != exitOK || r.stderr != "" {
		t.Fatalf("code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
	return r
}

func (r localRun) fails(t *testing.T, code int, want string) {
	t.Helper()
	if r.code != code || !strings.Contains(r.stderr, want) {
		t.Errorf("code=%d stderr=%q, want %d %q", r.code, r.stderr, code, want)
	}
}

func (c *localCase) reply(findings ...map[string]any) {
	c.t.Helper()
	data, err := json.Marshal(map[string]any{"findings": findings})
	if err != nil {
		c.t.Fatal(err)
	}
	writeFile(c.t, c.out, "findings.json", string(data))
}

// ids는 check가 만든 확인 요청의 지적 id다.
func (c *localCase) ids() []string {
	c.t.Helper()
	paths, err := filepath.Glob(filepath.Join(c.out, "verify-*.md"))
	if err != nil {
		c.t.Fatal(err)
	}
	var ids []string
	for _, p := range paths {
		ids = append(ids, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "verify-"), ".md"))
	}
	return ids
}

func (c *localCase) read(name string) string {
	c.t.Helper()
	return readSource(c.t, filepath.Join(c.out, name))
}

// checked는 지적 하나를 낸 뒤 check까지 돌리고 그 id를 준다.
func (c *localCase) checked() string {
	c.t.Helper()
	c.start().ok(c.t)
	c.reply(verifyFinding("오류를 삼킨다", "high"))
	c.step("check").ok(c.t)
	ids := c.ids()
	if len(ids) != 1 {
		c.t.Fatalf("확인 요청 = %q", ids)
	}
	return ids[0]
}

func TestLocalReviewsBranch(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	id := c.checked()
	writeFile(t, c.out, "verify-"+id+".json", sourceClaim)
	c.step("report").ok(t)

	res := readJSON[findingResult](t, filepath.Join(c.out, "result.json"))
	if len(res.Accepted) != 1 || res.Accepted[0].Grade != verify.ConfirmedBySource || res.Accepted[0].Form != policy.Statement {
		t.Fatalf("result = %+v", res)
	}
	if res.ReviewSHA != c.repo.git("rev-parse", "work") {
		t.Errorf("review_sha = %q", res.ReviewSHA)
	}
	report := c.read("review.md")
	for _, want := range []string{"자동 리뷰 지적 1건", "`a.go:4-5` [high] correctness", "> 오류를 삼킨다", "확인: 소스로만 확인"} {
		if !strings.Contains(report, want) {
			t.Errorf("review.md에 %q가 없다:\n%s", want, report)
		}
	}
}

// 요청은 analyze와 verify가 모델에게 보내는 글과 같아야 한다. 다르면 여기서 잰 품질을 봇의 것으로 볼 수 없다.
func TestLocalRequestsMatchModelInput(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	id := c.checked()

	finder := c.read("finder.md")
	rules := readJSON[rulesFile](t, filepath.Join(c.out, "rules.json"))
	if want := readSource(t, finderPrompt) + "\n" + modelInput(rules.Rules, []byte(c.read("review.diff"))); finder != want {
		t.Errorf("finder.md가 analyze의 입력과 다르다:\n%s", finder)
	}
	if !strings.Contains(finder, "base rule") || !strings.Contains(finder, "+func F() {") {
		t.Errorf("finder.md에 기준 커밋의 규칙이나 diff가 없다:\n%s", finder)
	}

	request := c.read("verify-" + id + ".md")
	if !strings.HasPrefix(request, readSource(t, verifierPrompt)+"\n===== BEGIN finding") {
		t.Errorf("확인 요청의 앞부분 = %q", request)
	}
	// verify와 같이 지적 모델의 자기 평가는 확인하는 쪽에 보이지 않는다.
	for _, hidden := range []string{"severity", "confidence", "correctness", "base rule"} {
		if strings.Contains(strings.TrimPrefix(request, readSource(t, verifierPrompt)), hidden) {
			t.Errorf("확인 요청에 %q가 보인다", hidden)
		}
	}
}

// 확인하지 않은 지적을 확인한 것처럼 적지 않는다.
func TestLocalReportWithoutVerdict(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reply  string
		reason verify.GradeReason
	}{
		"답 없음":     {"", verify.ReasonNoVerdict},
		"JSON 아님":  {"확인했습니다", verify.ReasonBadOutput},
		"너무 긴 답":   {strings.Repeat(" ", maxClaimBytes) + sourceClaim, verify.ReasonBadOutput},
		"파일과 다른 줄": {strings.Replace(sourceClaim, "!=", "==", 1), verify.ReasonEvidenceMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newLocalCase(t)
			id := c.checked()
			if tc.reply != "" {
				writeFile(t, c.out, "verify-"+id+".json", tc.reply)
			}
			got := c.step("report").ok(t)
			res := readJSON[findingResult](t, filepath.Join(c.out, "result.json"))
			if len(res.Accepted) != 1 || res.Accepted[0].Form != policy.Question || res.Accepted[0].Grade != verify.Unverified ||
				res.Accepted[0].GradeReason != tc.reason {
				t.Errorf("accepted = %+v, want 질문 %s", res.Accepted, tc.reason)
			}
			if !strings.Contains(c.read("review.md"), unverifiedLead) || !strings.Contains(got.stdout, "확인되지 않아 질문으로 적은 지적 1건") {
				t.Errorf("stdout=%q", got.stdout)
			}
		})
	}
}

func TestLocalCheckListsRejected(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.start().ok(t)
	outside := verifyFinding("없는 줄", "high")
	outside["start_line"], outside["end_line"] = 90, 91
	c.reply(verifyFinding("지적", "high"), outside)
	got := c.step("check").ok(t)
	for _, want := range []string{"통과 1건, 버림 1건", "2번째 지적: outside_hunk"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("stdout=%q, want %q", got.stdout, want)
		}
	}
	if len(c.ids()) != 1 {
		t.Errorf("확인 요청 = %q", c.ids())
	}
}

// 지적을 고쳐 다시 내면 check를 다시 돌린다. 앞의 지적에 쓴 답은 새 지적에 붙지 않는다.
func TestLocalCheckAgain(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	old := c.checked()
	writeFile(t, c.out, "verify-"+old+".json", sourceClaim)
	c.reply(verifyFinding("고쳐 쓴 지적", "high"))
	c.step("check").ok(t)
	c.step("report").ok(t)
	res := readJSON[findingResult](t, filepath.Join(c.out, "result.json"))
	if len(res.Accepted) != 1 || res.Accepted[0].ID == old || res.Accepted[0].Grade != verify.Unverified {
		t.Errorf("accepted = %+v", res.Accepted)
	}
	if ids := c.ids(); len(ids) != 1 || ids[0] == old {
		t.Errorf("남은 확인 요청 = %q", ids)
	}
}

func TestLocalNoFindings(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.start().ok(t)
	c.reply([]map[string]any{}...)
	writeFile(t, c.out, "findings.json", emptyFindings)
	c.step("check").ok(t)
	c.step("report").ok(t)
	if report := c.read("review.md"); !strings.Contains(report, "자동 리뷰 지적 0건") || !strings.Contains(report, "결함이 없다는 뜻이 아닙니다") {
		t.Errorf("review.md:\n%s", report)
	}
}

func TestLocalBadReply(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.start().ok(t)
	for _, step := range []string{"check", "report"} {
		c.step(step).fails(t, exitUsage, "--dir의 findings.json")
	}
	writeFile(t, c.out, "findings.json", "```json\n"+emptyFindings+"\n```")
	for _, step := range []string{"check", "report"} {
		c.step(step).fails(t, exitInput, "지적 파일을 해석할 수 없다")
	}
	assertNoFile(t, filepath.Join(c.out, "review.md"))
}

// 남이 쓴 diff의 지시가 쓰기 도구를 가진 에이전트에게 가지 않게, 자기 커밋만 받는다.
func TestLocalRefusesOthersCommits(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.repo.git("commit", "-q", "--allow-empty", "-m", "c", "--author", "x <other@example.invalid>")
	c.start().fails(t, exitInput, "다른 사람이 쓴 커밋 1개")
	assertNoFile(t, c.out)

	// 병합으로 들어온 커밋도 센다.
	c = newLocalCase(t)
	c.repo.git("checkout", "-q", "-b", "other", "main")
	c.repo.git("commit", "-q", "--allow-empty", "-m", "c", "--author", "x <other@example.invalid>")
	c.repo.git("checkout", "-q", "work")
	c.repo.git("merge", "-q", "--no-ff", "-m", "m", "other")
	c.start().fails(t, exitInput, "다른 사람이 쓴 커밋 1개")

	// 기준에 이미 있는 커밋은 세지 않는다.
	c.baseRev = "other"
	c.start().ok(t)
}

func TestLocalNeedsOwnEmail(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.repo.git("config", "--unset", "user.email")
	c.start().fails(t, exitInput, "user.email")
}

func TestLocalStartInput(t *testing.T) {
	t.Parallel()
	log := writeFile(t, t.TempDir(), "log", "--- PASS: TestF (0.00s)\n")
	for name, tc := range map[string]struct {
		change func(c *localCase)
		code   int
		want   string
	}{
		"customer":   {func(c *localCase) { c.extra = []string{"--data-scope", "customer"} }, exitInput, "customer"},
		"모르는 범위":     {func(c *localCase) { c.extra = []string{"--data-scope", "x"} }, exitUsage, "사용법"},
		"없는 기준":      {func(c *localCase) { c.baseRev = "nope" }, exitInput, "--base"},
		"빼는 모양의 기준":  {func(c *localCase) { c.baseRev = "^main" }, exitInput, "--base"},
		"없는 head":    {func(c *localCase) { c.extra = []string{"--head", "nope"} }, exitInput, "--head"},
		"커밋 없음":      {func(c *localCase) { c.baseRev = "work" }, exitInput, "리뷰할 커밋이 없다"},
		"바뀐 내용 없음":   {func(c *localCase) { c.repo.git("checkout", "-q", "main"); c.repo.commit(nil); c.baseRev = "HEAD~1" }, exitInput, "바뀐 내용이 없다"},
		"없는 봇 폴더":    {func(c *localCase) { c.botDir = c.t.TempDir() }, exitUsage, "--bot-dir의 "},
		"로그만":        {func(c *localCase) { c.extra = []string{"--test-log", log} }, exitUsage, "사용법"},
		"종료 코드만":     {func(c *localCase) { c.extra = []string{"--test-exit", "0"} }, exitUsage, "사용법"},
		"범위 밖 종료 코드": {func(c *localCase) { c.extra = []string{"--test-log", log, "--test-exit", "256"} }, exitUsage, "사용법"},
		"없는 로그":      {func(c *localCase) { c.extra = []string{"--test-log", log + "x", "--test-exit", "0"} }, exitUsage, "--test-log"},
		"커밋 안 한 변경의 테스트": {func(c *localCase) {
			writeFile(t, c.repo.dir, "a.go", "package b\n")
			c.extra = []string{"--test-log", log, "--test-exit", "0"}
		}, exitInput, "테스트 결과가 이 커밋의 것인지"},
		"다른 커밋의 테스트": {func(c *localCase) {
			c.repo.commit(nil)
			c.extra = []string{"--head", "HEAD~1", "--test-log", log, "--test-exit", "0"}
		}, exitInput, "테스트 결과가 이 커밋의 것인지"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newLocalCase(t)
			tc.change(c)
			c.start().fails(t, tc.code, tc.want)
			assertNoFile(t, c.out)
		})
	}
}

func TestLocalInputLimit(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	bot := t.TempDir()
	for _, dir := range []string{"rules", "prompts"} {
		if err := os.CopyFS(filepath.Join(bot, dir), os.DirFS(filepath.Join("../..", dir))); err != nil {
			t.Fatal(err)
		}
	}
	review := readSource(t, filepath.Join(bot, "rules", "review.yaml"))
	writeTestFile(t, filepath.Join(bot, "rules", "review.yaml"), strings.Replace(review, "max_input_bytes: 524288", "max_input_bytes: 100", 1))
	c.botDir = bot
	c.start().fails(t, exitInput, "입력이 한도(100바이트)를 넘었다")
	assertNoFile(t, c.out)
}

// 커밋하지 않은 변경은 리뷰에 들어가지 않는다. 들어간 것으로 알지 않게 알린다.
func TestLocalWarnsUncommitted(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	if got := c.start().ok(t); strings.Contains(got.stdout, "커밋하지 않은") {
		t.Errorf("stdout=%q", got.stdout)
	}
	c.out += "2"
	writeFile(t, c.repo.dir, "a.go", "package b\n")
	if got := c.start().ok(t); !strings.Contains(got.stdout, "커밋하지 않은 변경은 리뷰에 들어가지 않는다") {
		t.Errorf("stdout=%q", got.stdout)
	}
	if strings.Contains(c.read("finder.md"), "package b") {
		t.Error("커밋하지 않은 변경이 요청에 있다")
	}
}

func TestLocalTestResult(t *testing.T) {
	t.Parallel()
	pass := "=== RUN TestF\n--- PASS: TestF (0.00s)\n"
	refute := `{"evidence":[{"line":4,"quote":"if err != nil {"}],"counterexample":"","test":{"name":"TestF","log_line":"--- PASS: TestF (0.00s)"},"claim":"contradicts"}`
	c := newLocalCase(t)
	// 로그가 길면 끝부분만 쓴다. 자른 자리의 깨진 글자는 바꿔 둔다.
	log := writeFile(t, t.TempDir(), "log", strings.Repeat("가", maxLocalLogBytes)+"\n"+pass)
	c.extra = []string{"--test-log", log, "--test-exit", "0"}
	id := c.checked()
	test := readJSON[testResult](t, filepath.Join(c.out, "test.json"))
	if test.Status != testPassed || len(test.LogTail) > maxLocalLogBytes+6 || !strings.HasSuffix(test.LogTail, pass) {
		t.Errorf("status=%q len=%d", test.Status, len(test.LogTail))
	}
	writeFile(t, c.out, "verify-"+id+".json", refute)
	c.step("report").ok(t)
	if report := c.read("review.md"); !strings.Contains(report, "지적 0건. 제외: 테스트로 반증 1건") {
		t.Errorf("review.md:\n%s", report)
	}

	c = newLocalCase(t)
	c.start().ok(t)
	if test := readJSON[testResult](t, filepath.Join(c.out, "test.json")); test.Status != testNotRun {
		t.Errorf("테스트를 주지 않았는데 status=%q", test.Status)
	}
}

func TestLocalReportsRuleChange(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.repo.git("mv", "AGENTS.md", "notes.md") // 이름을 바꿔 규칙을 없애는 변경
	c.repo.commit(nil)
	c.start().ok(t)
	writeFile(t, c.out, "findings.json", emptyFindings)
	c.step("report").ok(t)
	if report := c.read("review.md"); !strings.Contains(report, "리뷰 규칙 파일이 바뀌었습니다: `AGENTS.md`") {
		t.Errorf("review.md:\n%s", report)
	}
}

func TestLocalReportLimit(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.start().ok(t)
	var found []map[string]any
	for i := range 30 {
		found = append(found, verifyFinding(fmt.Sprintf("지적%d 서로%d 다른%d 글%d", i, i, i, i), "high"))
	}
	c.reply(found...)
	got := c.step("check").ok(t)
	// rules/review.yaml의 verifier.max_findings
	if len(c.ids()) != 20 || !strings.Contains(got.stdout, "한도나 파일 때문에 확인하지 않는 지적 10건") {
		t.Errorf("요청 %d개, stdout=%q", len(c.ids()), got.stdout)
	}
	c.step("report").ok(t)
	if res := readJSON[findingResult](t, filepath.Join(c.out, "result.json")); len(res.Accepted) != 30 {
		t.Errorf("accepted %d건", len(res.Accepted))
	}
}

func TestLocalUsage(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	for _, args := range [][]string{{}, {"x"}, {"start"}, {"check"}, {"report", "--bot-dir", "../.."}} {
		c.exec(args...).fails(t, exitUsage, "reviewbot local start")
	}
	c.start().ok(t)
	c.start().fails(t, exitUsage, "출력 폴더가 이미 있다")
}

// 사용자의 git 설정이 출력을 바꿔도 판정은 같아야 한다.
func TestLocalIgnoresGitConfig(t *testing.T) {
	t.Parallel()
	c := newLocalCase(t)
	c.repo.git("config", "status.showUntrackedFiles", "no")
	writeFile(t, c.repo.dir, "new.go", "package a\n")
	if got := c.start().ok(t); !strings.Contains(got.stdout, "커밋하지 않은 변경") {
		t.Errorf("추적하지 않는 파일을 보지 못했다: %q", got.stdout)
	}

	// 서명한 커밋에 log.showSignature를 켜면 서명 글이 출력에 섞인다.
	c = newLocalCase(t)
	signed := strings.Replace(c.repo.git("cat-file", "commit", "HEAD"), "\n\n",
		"\ngpgsig -----BEGIN PGP SIGNATURE-----\n \n x\n -----END PGP SIGNATURE-----\n\n", 1)
	object := writeFile(t, t.TempDir(), "commit", signed+"\n")
	c.repo.git("reset", "-q", "--hard", c.repo.git("hash-object", "-t", "commit", "-w", object))
	gpg := filepath.Join(t.TempDir(), "gpg")
	if err := os.WriteFile(gpg, []byte("#!/bin/sh\necho 'gpg: 서명 확인' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	c.repo.git("config", "gpg.program", gpg)
	c.repo.git("config", "log.showSignature", "true")
	if out := c.repo.git("log", "-1", "--format=%ae"); out == localEmail {
		t.Fatal("서명 글이 섞이지 않아 이 테스트가 아무것도 보지 못한다")
	}
	c.start().ok(t)
}
