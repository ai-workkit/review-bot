package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ai-workkit/review-bot/finding"
	"github.com/ai-workkit/review-bot/model"
	"github.com/ai-workkit/review-bot/policy"
	"github.com/ai-workkit/review-bot/verify"
)

const localUsage = `       reviewbot local start --bot-dir <폴더> --base <커밋> --data-scope <internal|customer> --out <새 폴더>
                     [--repo-dir <폴더>] [--head <커밋>] [--test-log <파일> --test-exit <종료 코드>]
       reviewbot local <check|report> --bot-dir <폴더> --dir <start의 --out> [--repo-dir <폴더>]`

const (
	// maxLocalLogBytes는 리뷰 워크플로의 test job이 남기는 로그 길이와 같다.
	maxLocalLogBytes = 64 << 10
	localFindings    = "findings.json"
)

var checkRequestRe = regexp.MustCompile(`^verify-[0-9a-f]{16}\.md$`)

// runLocal은 push하기 전의 자기 커밋을 리뷰한다. 모델을 부르지 않는다.
// 모델에게 보낼 글을 파일로 내고, 사람이 쓰던 에이전트가 파일로 쓴 답을 봇과 같은 규칙 코드로 판정한다.
func runLocal(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "start":
			return runLocalStart(args[1:], stdout, stderr)
		case "check", "report":
			return runLocalStep(args[0], args[1:], stdout, stderr)
		}
	}
	say(stderr, usage)
	return exitUsage
}

func runLocalStart(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("local start", flag.ContinueOnError)
	botDir := fl.String("bot-dir", "", "rules와 prompts가 있는 review-bot 폴더")
	repoDir := fl.String("repo-dir", ".", "리뷰할 저장소")
	base := fl.String("base", "", "기준 커밋이나 브랜치")
	head := fl.String("head", "HEAD", "리뷰할 커밋이나 브랜치")
	scope := fl.String("data-scope", "", "데이터 범위")
	testLog := fl.String("test-log", "", "head에서 돌린 테스트의 로그")
	testExit := fl.Int("test-exit", -1, "그 테스트의 종료 코드")
	out := fl.String("out", "", "출력 폴더")
	stderr, ok := parseArgs(fl, args, stderr)
	if !ok || fl.NArg() > 0 || *botDir == "" || *repoDir == "" || *base == "" || *head == "" || *out == "" ||
		(*scope != "internal" && *scope != "customer") ||
		(*testLog == "") != (*testExit == -1) || *testExit < -1 || *testExit > 255 {
		say(stderr, usage)
		return exitUsage
	}
	if *scope == "customer" {
		say(stderr, "data-scope가 customer라 모델 입력을 만들지 않는다")
		return exitInput
	}

	rules, code, err := loadRules(*botDir)
	if err != nil {
		say(stderr, err)
		return code
	}
	prompt, code, err := readLimited(filepath.Join(*botDir, "prompts", "finder.md"), maxPromptBytes)
	if err != nil {
		say(stderr, err)
		return code
	}
	repo := gitRepo(*repoDir)
	meta := contextMeta{DataScope: *scope}
	for _, rev := range []struct {
		flag, name string
		sha        *string
	}{{"--base", *base, &meta.BaseSHA}, {"--head", *head, &meta.HeadSHA}} {
		if *rev.sha, err = repo.resolve(rev.name); err != nil {
			say(stderr, "저장소에 커밋이 없다:", rev.flag)
			return exitInput
		}
	}
	commits, err := repo.ownCommits(meta.BaseSHA, meta.HeadSHA)
	if err != nil {
		say(stderr, err)
		return exitInput
	}
	clean, err := repo.cleanAt(meta.HeadSHA)
	if err != nil {
		say(stderr, err)
		return exitInput
	}

	test := testResult{Version: 1}
	if *testLog != "" {
		if !clean {
			say(stderr, "작업 폴더가 --head의 커밋과 달라 테스트 결과가 이 커밋의 것인지 알 수 없다")
			return exitInput
		}
		test.ExitCode = testExit
		if test.LogTail, err = readTail(*testLog, maxLocalLogBytes); err != nil {
			say(stderr, err)
			return exitUsage
		}
	}
	files, baseRules, err := contextFiles(repo, meta, test.withStatus())
	if err != nil {
		say(stderr, err)
		return exitInput
	}
	req := model.Request{System: string(prompt), User: modelInput(baseRules, files["review.diff"])}
	if failure := inputLimit(req, rules.Finder()); failure != nil {
		say(stderr, failure.message)
		return exitInput
	}
	files["finder.md"] = requestFile(req)
	if err := writeDirAtomic(*out, files); err != nil {
		say(stderr, err)
		return exitUsage
	}

	var b strings.Builder
	fmt.Fprintf(&b, "커밋 %d개를 리뷰한다(%s...%s)\n", commits, meta.BaseSHA[:12], meta.HeadSHA[:12])
	if !clean {
		b.WriteString("작업 폴더가 --head의 커밋과 다르다. 커밋하지 않은 변경은 리뷰에 들어가지 않는다\n")
	}
	b.WriteString("다음: 에이전트가 finder.md를 끝까지 읽고 답을 " + localFindings + "에 쓴다. 그 뒤 reviewbot local check\n")
	return writeOut(stdout, stderr, b.String())
}

// runLocalStep은 지적 답을 읽어 확인 요청을 만들거나(check) 확인 답까지 읽어 결과를 만든다(report).
func runLocalStep(step string, args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("local "+step, flag.ContinueOnError)
	botDir := fl.String("bot-dir", "", "rules와 prompts가 있는 review-bot 폴더")
	repoDir := fl.String("repo-dir", ".", "리뷰할 저장소")
	dir := fl.String("dir", "", "local start의 출력 폴더")
	stderr, ok := parseArgs(fl, args, stderr)
	if !ok || fl.NArg() > 0 || *botDir == "" || *repoDir == "" || *dir == "" {
		say(stderr, usage)
		return exitUsage
	}
	rules, code, err := loadRules(*botDir)
	if err != nil {
		say(stderr, err)
		return code
	}
	in, code, err := readCheckInput(*dir, filepath.Join(*dir, localFindings))
	if err != nil {
		say(stderr, err)
		return code
	}
	repo := gitRepo(*repoDir)
	verdicts, pending, err := repo.pendingChecks(in.meta.HeadSHA, rules, in.result.Accepted)
	if err != nil {
		say(stderr, err)
		return exitInput
	}

	var text string
	if step == "check" {
		prompt, readCode, readErr := readLimited(filepath.Join(*botDir, "prompts", "verifier.md"), maxPromptBytes)
		if readErr != nil {
			say(stderr, readErr)
			return readCode
		}
		text, err = writeCheckRequests(*dir, string(prompt), in, pending)
	} else {
		text, err = writeLocalReport(*dir, repo, rules, in, verdicts, pending)
	}
	if err != nil {
		say(stderr, err)
		return exitUsage
	}
	return writeOut(stdout, stderr, text)
}

// writeCheckRequests는 지적마다 확인 요청을 쓴다. 지적을 고쳐 다시 부르면 앞의 요청은 지운다.
func writeCheckRequests(dir, prompt string, in checkInput, pending []pendingCheck) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if checkRequestRe.MatchString(e.Name()) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				return "", err
			}
		}
	}
	for _, p := range pending {
		req := model.Request{System: prompt, User: verifierInput(p.finding, p.lines, in.test)}
		if err := writeFileAtomic(filepath.Join(dir, "verify-"+p.finding.ID+".md"), requestFile(req)); err != nil {
			return "", err
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "지적 검사: 통과 %d건, 버림 %d건\n", len(in.result.Accepted), len(in.result.Rejected))
	for _, r := range in.result.Rejected {
		// 경로는 에이전트가 쓴 글이라 옮기지 않는다.
		fmt.Fprintf(&b, "- %d번째 지적: %s\n", r.Index+1, joinReasons(r.Reasons))
	}
	if n := len(in.result.Accepted) - len(pending); n > 0 {
		fmt.Fprintf(&b, "한도나 파일 때문에 확인하지 않는 지적 %d건. 결과에는 질문으로 적는다\n", n)
	}
	if len(pending) == 0 {
		b.WriteString("다음: 확인할 지적이 없다. reviewbot local report\n")
		return b.String(), nil
	}
	fmt.Fprintf(&b, "다음: 지적을 내지 않은 새 에이전트 세션이 verify-*.md %d개를 하나씩 읽고 답을 같은 이름의 .json에 쓴다. 그 뒤 reviewbot local report\n", len(pending))
	return b.String(), nil
}

// writeLocalReport는 확인 답으로 등급을 정해 result.json과 review.md를 쓴다. 답이 없거나 읽지 못하면 질문이다.
func writeLocalReport(dir string, repo gitRepo, rules policy.Rules, in checkInput, verdicts []verify.Verdict, pending []pendingCheck) (string, error) {
	for _, p := range pending {
		id := p.finding.ID
		data, code, err := readLimited(filepath.Join(dir, "verify-"+id+".json"), maxClaimBytes)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			verdicts[p.index] = verify.Skip(id, verify.ReasonNoVerdict)
			continue
		case err != nil && code == exitUsage:
			return "", err
		case err != nil:
			verdicts[p.index] = verify.Skip(id, verify.ReasonBadOutput)
			continue
		}
		claim, err := verify.DecodeClaim(string(data))
		if err != nil {
			verdicts[p.index] = verify.Skip(id, verify.ReasonBadOutput)
			continue
		}
		verdicts[p.index] = verify.Judge(p.finding, p.lines, verify.Test{Status: in.test.Status, LogTail: in.test.LogTail}, claim)
	}
	byID := make(map[string]verify.Verdict, len(verdicts))
	for _, v := range verdicts {
		byID[v.ID] = v
	}
	res := planResult{Rejected: map[finding.Reason]int{}}
	judged := res.judge(rules, in.meta.HeadSHA, in.result, byID, nil)
	changed, err := repo.changedRuleFiles(in.meta.BaseSHA, in.meta.HeadSHA)
	if err != nil {
		return "", err
	}

	doc, err := encodeJSON(judged)
	if err != nil {
		return "", err
	}
	if err := writeFileAtomic(filepath.Join(dir, "result.json"), doc); err != nil {
		return "", err
	}
	count := countLine(res)
	var intro strings.Builder
	fmt.Fprintf(&intro, "## 로컬 리뷰\n\n%s...%s. 지적은 에이전트가 썼고, 규칙 코드가 확인한 정도는 지적마다 「확인」에 있습니다. PR에는 올리지 않았습니다.\n",
		in.meta.BaseSHA[:12], in.meta.HeadSHA[:12])
	if len(changed) > 0 {
		intro.WriteString("\n리뷰 규칙 파일이 바뀌었습니다: " + pathList(changed) + ". 리뷰에는 기준 커밋의 규칙을 썼습니다.\n")
	}
	intro.WriteString("\n" + count + "\n")
	if len(judged.Accepted) == 0 {
		intro.WriteString("\n결함이 없다는 뜻이 아닙니다.\n")
	}
	report := findingList(judged.Accepted, intro.String(), func(n int) string {
		return fmt.Sprintf("\n나머지 %d건은 result.json에 있음\n", n)
	})
	if err := writeFileAtomic(filepath.Join(dir, "review.md"), []byte(report)); err != nil {
		return "", err
	}
	text := count + "\n"
	if n := res.Grades[verify.Unverified]; n > 0 {
		text += fmt.Sprintf("확인되지 않아 질문으로 적은 지적 %d건\n", n)
	}
	return text + "결과: review.md, result.json\n", nil
}

// requestFile은 모델 요청 하나를 에이전트가 읽을 파일로 만든다.
func requestFile(req model.Request) []byte { return []byte(req.System + "\n" + req.User) }

func joinReasons(reasons []finding.Reason) string {
	out := make([]string, len(reasons))
	for i, r := range reasons {
		out[i] = string(r)
	}
	return strings.Join(out, ", ")
}

// loadRules는 review-bot 폴더의 rules를 읽는다. 오류일 때만 code가 의미를 갖는다.
func loadRules(botDir string) (policy.Rules, int, error) {
	rules, err := policy.Load(filepath.Join(botDir, "rules"))
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return rules, exitUsage, err
	}
	return rules, exitInput, err
}

// readTail은 파일의 끝 limit 바이트다. 자른 자리의 깨진 글자는 JSON으로 쓸 때 U+FFFD가 된다.
func readTail(path string, limit int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }() // 읽기 전용이라 닫기 실패는 결과에 영향이 없다
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.NewSectionReader(f, max(0, info.Size()-limit), limit))
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func writeOut(stdout, stderr io.Writer, text string) int {
	if _, err := io.WriteString(stdout, text); err != nil {
		say(stderr, err)
		return exitUsage
	}
	return exitOK
}

// resolve는 커밋이나 브랜치 이름을 커밋 SHA로 바꾼다.
func (r gitRepo) resolve(rev string) (string, error) {
	out, err := r.run("rev-parse", "--verify", "--quiet", rev+"^{commit}")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	// ^main 같은 이름은 rev-parse가 앞에 ^를 붙인 글을 내고 성공한다.
	if !shaRe.MatchString(sha) {
		return "", errors.New("커밋 이름이 아니다")
	}
	return sha, nil
}

// ownCommits는 base에 없는 head의 커밋 수다. 다른 사람이 쓴 커밋이 있으면 오류다.
// 답을 쓰는 에이전트는 쓰기 도구를 가졌을 수 있어, 남이 쓴 diff의 지시를 읽히지 않는다.
// 작성자 이메일은 꾸밀 수 있으므로 남의 브랜치를 실수로 여는 것만 막는다.
func (r gitRepo) ownCommits(base, head string) (int, error) {
	out, err := r.run("config", "user.email")
	email := strings.TrimSpace(string(out))
	if err != nil || email == "" {
		return 0, errors.New("git의 user.email이 없어 자기 커밋인지 알 수 없다")
	}
	out, err = r.run("log", "-z", "--no-show-signature", "--format=%ae", base+".."+head, "--")
	if err != nil {
		return 0, err
	}
	authors := splitNUL(out)
	if len(authors) == 0 {
		return 0, errors.New("기준 뒤에 리뷰할 커밋이 없다")
	}
	others := 0
	for _, a := range authors {
		if a != email {
			others++
		}
	}
	if others > 0 {
		return 0, fmt.Errorf("다른 사람이 쓴 커밋 %d개가 있어 리뷰하지 않는다. 기준에 이미 병합된 것이면 --base를 최신으로 맞춘다", others)
	}
	_, code, err := r.runStatus("diff", "--quiet", "--no-ext-diff", base+"..."+head, "--")
	if err != nil {
		return 0, err
	}
	if code == 0 {
		return 0, errors.New("기준과 견줘 바뀐 내용이 없다")
	}
	return len(authors), nil
}

// cleanAt은 작업 폴더가 head 커밋과 같은지다. 추적하지 않는 파일도 다른 것으로 본다.
func (r gitRepo) cleanAt(head string) (bool, error) {
	current, err := r.resolve("HEAD")
	if err != nil {
		return false, err
	}
	out, err := r.run("status", "--porcelain", "--untracked-files=normal")
	return current == head && len(out) == 0, err
}

// changedRuleFiles는 base...head에서 바뀐 규칙 파일이다. 이름을 바꾼 파일은 앞뒤 이름을 모두 본다.
func (r gitRepo) changedRuleFiles(base, head string) ([]string, error) {
	out, err := r.run("diff", "--name-only", "-z", "--no-renames", "--no-ext-diff", base+"..."+head, "--")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(splitNUL(out), func(p string) bool { return !isRuleFile(p) }), nil
}
