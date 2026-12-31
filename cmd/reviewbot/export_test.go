package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ai-workkit/bot-record/langfuse/langfusetest"

	"github.com/ai-workkit/review-bot/score"
)

const okRunFile = `{"version":1,"stage":"finder","status":"success","reason":"","provider":"p","request_model":"m",` +
	`"response_model":"m-1","prompt_version":"p1","rule_version":"r1","started_at":"%s",` +
	`"ended_at":"2026-01-01T00:10:00Z","calls":1,"input_tokens":10,"output_tokens":5,"cost_usd":0.01}`

// recordRun은 record 명령으로 리뷰 실행 하나를 out에 남긴다.
func recordRun(t *testing.T, out, sha, start string, extra ...string) {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "finder.json", fmt.Sprintf(okRunFile, start))
	args := append(modelRunArgs(dir, out, "--review-sha", sha), extra...)
	if code, _, stderr := exec(t, args...); code != exitOK {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
}

// reportFile은 리뷰 커밋 sha에 단 지적의 채점 결과다.
func reportFile(t *testing.T, sha string, change func(*score.Report)) string {
	t.Helper()
	yes, no := true, false
	rec := func(id string, author score.Author, value *bool, reason score.Reason) score.Record {
		return score.Record{Name: score.AppliedBeforeMerge, FindingID: id, Author: author, Value: value, Undecidable: reason,
			ReviewSHA: sha, Path: "a.go", StartLine: 1, EndLine: 1}
	}
	rep := score.Report{
		Version: score.ReportVersion, Name: score.AppliedBeforeMerge, Repository: "example/repo", PRNumber: 7, MergeSHA: "m",
		Scores: []score.Record{
			rec("f1", score.Bot, &yes, ""), rec("f2", score.Bot, &no, ""),
			rec("f3", score.Bot, nil, score.ReasonMoved), rec("comment-9", score.Human, &yes, ""),
		},
	}
	if change != nil {
		change(&rep)
	}
	data, err := json.Marshal(rep)
	if err != nil {
		t.Fatal(err)
	}
	return writeFile(t, t.TempDir(), "report.json", string(data))
}

func TestScoreExport(t *testing.T) {
	runs := filepath.Join(t.TempDir(), "runs.jsonl")
	recordRun(t, runs, "aaa", "2026-01-01T00:00:00Z")
	recordRun(t, runs, "bbb", "2026-01-01T00:05:00Z")
	recordRun(t, runs, "bbb", "2026-01-01T00:06:00Z", "--pr", "8")
	recordRun(t, runs, "bbb", "2026-01-01T00:07:00Z", "--repository", "example/other")
	code, stdout, stderr := exec(t, "score", "export", "--report", reportFile(t, "bbb", nil), "--runs", runs)
	if code != exitOK || stderr != "2건을 내보냄. 사람 댓글 1건, 판정 불가 1건은 뺌\n" {
		t.Fatalf("code=%d stderr=%q", code, stderr)
	}
	// python3 -c "import hashlib; print(hashlib.sha256(b'review-bot\0example/repo\0example/repo#7\0\0' + b'1767225900000000000').hexdigest()[:32])"
	const trace = "6aad9703be1c9861becb67425adde2d8"
	want := `{"trace_id":"` + trace + `","name":"applied_before_merge","value":true,"subject":"f1"}` + "\n" +
		`{"trace_id":"` + trace + `","name":"applied_before_merge","value":false,"subject":"f2"}` + "\n"
	if stdout != want {
		t.Errorf("stdout:\n%s기대:\n%s", stdout, want)
	}
}

// 어느 실행의 지적인지 모르면 trace를 지어내지 않는다.
func TestScoreExportRefuses(t *testing.T) {
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs.jsonl")
	recordRun(t, runs, "aaa", "2026-01-01T00:00:00Z")
	recordRun(t, runs, "bbb", "2026-01-01T00:05:00Z")
	recordRun(t, runs, "bbb", "2026-01-01T00:06:00Z")
	spans := filepath.Join(dir, "spans.jsonl")
	if code, _, stderr := exec(t, recordArgs(spans)...); code != exitOK {
		t.Fatal(stderr)
	}
	ok := reportFile(t, "aaa", nil)
	missing := filepath.Join(dir, "missing")
	out := filepath.Join(dir, "out.jsonl")
	for _, c := range []struct {
		name   string
		report string
		runs   string
		code   int
		stderr string
	}{
		{"실행 없음", reportFile(t, "ccc", nil), runs, exitInput, "리뷰한 커밋의 실행 기록이 없다"},
		{"다른 PR", reportFile(t, "aaa", func(r *score.Report) { r.PRNumber = 9 }), runs, exitInput, "리뷰한 커밋의 실행 기록이 없다"},
		{"같은 커밋을 두 번 리뷰", reportFile(t, "bbb", nil), runs, exitInput, "실행 기록이 둘 이상이다"},
		{"시각 없는 기록", ok, spans, exitInput, "--runs의 1번째 줄"},
		{"다른 채점", reportFile(t, "aaa", func(r *score.Report) { r.Name = "revert_or_fix_within_14d" }), runs, exitInput, "merged나 outdated의 결과가 아니다"},
		{"한 줄의 이름이 다름", reportFile(t, "aaa", func(r *score.Report) { r.Scores[1].Name = score.Outdated7d }), runs, exitInput, "2번째 채점"},
		{"같은 지적 둘", reportFile(t, "aaa", func(r *score.Report) { r.Scores[1].FindingID = "f1" }), runs, exitInput, "2번째 채점"},
		{"지적 id 없음", reportFile(t, "aaa", func(r *score.Report) { r.Scores[0].FindingID = "" }), runs, exitInput, "1번째 채점"},
		{"모르는 작성 주체", reportFile(t, "aaa", func(r *score.Report) { r.Scores[3].Author = "x" }), runs, exitInput, "4번째 채점"},
		{"값과 이유가 함께 있음", reportFile(t, "aaa", func(r *score.Report) { r.Scores[0].Undecidable = score.ReasonMoved }), runs, exitInput, "1번째 채점"},
		{"보고서 형식 아님", writeFile(t, t.TempDir(), "x.json", `{"extra":1}`), runs, exitInput, "--report"},
		{"보고서 없음", missing, runs, exitUsage, "--report"},
		{"실행 기록 없음", ok, missing, exitUsage, "--runs"},
		{"인자 없음", "", runs, exitUsage, "reviewbot score export"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := exec(t, "score", "export", "--report", c.report, "--runs", c.runs, "--out", out)
			if code != c.code || stdout != "" || !strings.Contains(stderr, c.stderr) {
				t.Errorf("code=%d want %d stdout=%q stderr=%q", code, c.code, stdout, stderr)
			}
			assertNoFile(t, out)
		})
	}
}

// tool은 go.mod에 고정한 bot-record의 명령을 돌린다.
func tool(t *testing.T, stdin string, env []string, name string, args ...string) {
	t.Helper()
	in, err := os.Open(stdin)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	cmd := osexec.CommandContext(t.Context(), "go", append([]string{"tool", name}, args...)...)
	var stderr bytes.Buffer
	cmd.Stdin, cmd.Stderr = in, &stderr
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, stderr.String())
	}
}

// 채점, 내보내기, 송신을 실제 명령으로 잇는다. 두 번 보내도 그대로다.
func TestScoreExportToLangfuse(t *testing.T) {
	common, dir := scoreFixture(t)
	sha := common[slices.Index(common, "--review-sha")+1]
	runs, lines := filepath.Join(dir, "runs.jsonl"), filepath.Join(dir, "lines.jsonl")
	recordRun(t, runs, sha, "2026-01-01T00:00:00Z")
	srv := langfusetest.New(t)
	env := []string{"LANGFUSE_BASE_URL=" + srv.URL, "LANGFUSE_PUBLIC_KEY=pk", "LANGFUSE_SECRET_KEY=sk"}
	for range 2 {
		tool(t, runs, nil, "botrecord-emit", "-endpoint", srv.Traces(), "-service", "review-bot", "-batch")
		for _, mode := range [][]string{{"merged"}, {"outdated", "--ref", "main"}} {
			report := filepath.Join(dir, "report.json")
			for _, args := range [][]string{
				append(append([]string{"score"}, mode...), append(common, "--out", report)...),
				{"score", "export", "--report", report, "--runs", runs, "--out", lines},
			} {
				if code, _, stderr := exec(t, args...); code != exitOK {
					t.Fatalf("%v: code=%d stderr=%q", args[:2], code, stderr)
				}
			}
			tool(t, lines, env, "botrecord-score")
		}
	}
	spans := srv.Observations()
	if len(spans) != 2 || spans[0].TraceID != spans[1].TraceID {
		t.Fatalf("span = %+v, 기대 한 trace의 둘", spans)
	}
	var got []string
	for _, s := range srv.Scores() {
		if s["traceId"] != spans[0].TraceID {
			t.Errorf("다른 trace의 Score: %v", s)
		}
		got = append(got, fmt.Sprint(s["name"], " ", s["value"]))
	}
	slices.Sort(got)
	if want := []string{"applied_before_merge 1", "outdated_7d 1"}; !slices.Equal(got, want) {
		t.Errorf("Score = %v, 기대 %v", got, want)
	}
}
