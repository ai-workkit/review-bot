package main

import (
	"os"
	stdexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fetchHistory는 script를 본문으로 갖는 가짜 gh로 fetch-history.sh를 실행하고 요청 목록과 출력 폴더를 돌려준다.
func fetchHistory(t *testing.T, script string) (requests []string, out string, err error) {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	writeFile(t, bin, "gh", "#!/usr/bin/env bash\necho \"$*\" >> \"$GH_LOG\"\n"+script)
	if err := os.Chmod(filepath.Join(bin, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(t.TempDir(), "history")
	cmd := stdexec.Command("bash", "../../scripts/fetch-history.sh", "o/r", "12", out)
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "GH_LOG="+log)
	msg, err := cmd.CombinedOutput()
	t.Logf("%s", msg)
	return strings.Split(strings.TrimSpace(readSource(t, log)), "\n"), out, err
}

func TestFetchHistoryRequests(t *testing.T) {
	requests, out, err := fetchHistory(t, "echo '[{\"artifacts\":[]}]'\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"api --paginate --slurp repos/o/r/actions/artifacts?name=reviewbot-record-pr12&per_page=100",
		"api --paginate --slurp repos/o/r/actions/artifacts?name=reviewbot-result-pr12&per_page=100",
	}
	if !slices.Equal(requests, want) {
		t.Errorf("gh 호출 = %q", requests)
	}
	for file, name := range map[string]string{"record.json": "reviewbot-record-pr12", "result.json": "reviewbot-result-pr12"} {
		if got, code, err := readHistory(out, file, name, gateRunID); err != nil || len(got) != 0 {
			t.Errorf("%s: %v code=%d err=%v", file, got, code, err)
		}
	}
}

// 첫 목록만 실패해도 이력이 없는 것으로 보지 않고 실패한다. 뒤의 요청은 성공하므로 set -e가 없으면 0으로 끝난다.
func TestFetchHistoryFailsWhenListFails(t *testing.T) {
	_, _, err := fetchHistory(t, `case "$*" in *-record-*) exit 1 ;; esac; echo '[{"artifacts":[]}]'`+"\n")
	if err == nil {
		t.Error("이력을 읽지 못했는데 종료 코드가 0이다")
	}
}

// runStep은 워크플로 파일에 적힌 단계의 run을 dir에서 그대로 실행한다.
func runStep(t *testing.T, workflow, job, step, dir string, env ...string) error {
	t.Helper()
	wf, err := parseYAML([]byte(readSource(t, workflow)))
	if err != nil {
		t.Fatal(err)
	}
	steps, _ := asMap(asMap(wf["jobs"])[job])["steps"].([]any)
	i := slices.IndexFunc(steps, func(s any) bool { return asMap(s)["name"] == step })
	if i < 0 {
		t.Fatalf("%s job에 %s 단계가 없다", job, step)
	}
	script, _ := asMap(steps[i])["run"].(string)
	// Actions가 shell을 적지 않은 run에 쓰는 것과 같은 꼴이다.
	cmd := stdexec.Command("bash", "-e", writeFile(t, t.TempDir(), "step.sh", script))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	msg, err := cmd.CombinedOutput()
	t.Logf("%s", msg)
	return err
}

// buildReviewbot은 bin/reviewbot을 빌드하고 폴더를 돌려준다.
func buildReviewbot(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if msg, err := stdexec.Command("go", "build", "-o", filepath.Join(bin, "reviewbot"), ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, msg)
	}
	return bin
}

// gateStep은 재리뷰 판정 단계를 실행한다. 빌드한 reviewbot과 실제 규칙을 쓴다.
func gateStep(t *testing.T, bin, repoDir, base, head string, records []map[string]any) (output, summary string, err error) {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work, temp := t.TempDir(), t.TempDir()
	for link, target := range map[string]string{
		filepath.Join(work, "tool"): root, filepath.Join(work, "base"): repoDir, filepath.Join(temp, "bin"): bin,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	history := filepath.Join(temp, "history")
	if err := os.Mkdir(history, 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, history, "record.json", historyJSON(t, records))
	writeFile(t, history, "result.json", historyJSON(t, nil))
	outFile, sumFile := writeFile(t, temp, "output", ""), writeFile(t, temp, "summary", "")
	err = runStep(t, reviewWorkflow, "analyze", "재리뷰 판정", work, "RUNNER_TEMP="+temp, "GITHUB_RUN_ID=100", "PR_NUMBER=12",
		"BASE_SHA="+base, "HEAD_SHA="+head, "GITHUB_OUTPUT="+outFile, "GITHUB_STEP_SUMMARY="+sumFile)
	return readSource(t, outFile), readSource(t, sumFile), err
}

// 상한 다음 실행은 모델 단계를 여는 출력이 false다. 판정하지 못하면 출력 없이 실패한다.
func TestReviewWorkflowGateStep(t *testing.T) {
	bin := buildReviewbot(t)
	repo, base, _, head := twoCommits(t)
	for _, c := range []struct {
		name, head string
		runs       int
		output     string
		summary    string
	}{
		{"below_limit", head, 4, "run=true\n", "first_review"},
		{"at_limit", head, 5, "run=false\n", "run_limit"},
		{"unknown_head", strings.Repeat("c", 40), 0, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			output, summary, err := gateStep(t, bin, repo.dir, base, c.head, records(c.runs))
			if output != c.output || (err != nil) != (c.output == "") || !strings.Contains(summary, c.summary) {
				t.Errorf("output=%q summary=%q err=%v", output, summary, err)
			}
		})
	}
}
