package main

import (
	"fmt"
	"os"
	stdexec "os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/review-bot/weekly"
)

const collectWorkflow = "../../.github/workflows/collect.yml"

// checkCollectWorkflow는 쓰기 권한과 비밀값이 없고 토큰을 받기 단계에만 두는지 본다.
func checkCollectWorkflow(src []byte) []string {
	return scheduledWorkflow{
		job: "collect", permissions: map[string]any{"actions": "read", "contents": "read", "pull-requests": "read"},
		tokenStep: "PR과 리뷰 결과 받기", upload: true,
	}.check(src)
}

func TestCollectWorkflow(t *testing.T) {
	if bad := checkCollectWorkflow([]byte(readSource(t, collectWorkflow))); bad != nil {
		t.Errorf("어긴 규칙: %v", bad)
	}
}

func TestCollectWorkflowCatchesMutations(t *testing.T) {
	src := readSource(t, collectWorkflow)
	const build = "      - name: reviewbot 빌드\n"
	for name, c := range map[string]struct{ old, new, rule string }{
		"contents_write":  {"      contents: read\n", "      contents: write\n", rulePermissions},
		"pulls_write":     {"      pull-requests: read\n", "      pull-requests: write\n", rulePermissions},
		"secret":          {"          WEEK: ${{ inputs.week }}\n", "          WEEK: ${{ secrets.KEY }}\n", ruleSecrets},
		"token_elsewhere": {"          WEEK: ${{ inputs.week }}\n", "          WEEK: ${{ github.token }}\n", ruleToken},
		"run_expression":  {`week-range.sh "$WEEK"`, `week-range.sh "${{ inputs.week }}"`, ruleRun},
		"pull_request":    {"on:\n", "on:\n  pull_request:\n", ruleTrigger},
		"other_ref":       {"ref: main", "ref: ${{ github.head_ref }}", ruleCheckout},
		"credentials":     {"persist-credentials: false", "persist-credentials: true", ruleCheckout},
		"unpinned_upload": {"actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9", "actions/upload-artifact@v7", ruleUses},
		"ignore_error":    {build, build + "        continue-on-error: true\n", ruleForbidden},
		"second_job":      {"jobs:\n", "jobs:\n  other:\n    runs-on: ubuntu-latest\n", ruleJobs},
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(src, c.old) {
				t.Fatalf("워크플로에 %q가 없다", c.old)
			}
			if bad := checkCollectWorkflow([]byte(strings.Replace(src, c.old, c.new, 1))); !slices.Contains(bad, c.rule) {
				t.Errorf("%s를 못 잡았다: %v", c.rule, bad)
			}
		})
	}
}

func weekRange(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := stdexec.Command("bash", append([]string{"../../scripts/week-range.sh"}, args...)...)
	cmd.Stderr = t.Output()
	out, err := cmd.Output()
	return string(out), err
}

func rangeLine(w weekly.Week) string {
	return fmt.Sprintf("%s %s %s\n", w, w.Start().Format(time.DateOnly), w.End().Format(time.DateOnly))
}

// 셸의 날짜 계산을 collect가 쓰는 weekly.Week와 대조한다.
func TestWeekRangeMatchesWeek(t *testing.T) {
	// 1월 1일이 월요일부터 일요일까지인 해와 53주가 있는 해가 모두 든다.
	for year := 2020; year <= 2032; year++ {
		for _, num := range []int{1, 2, 52, 53} {
			s := fmt.Sprintf("%04d-W%02d", year, num)
			got, err := weekRange(t, s)
			w, wantErr := weekly.ParseWeek(s)
			if (err != nil) != (wantErr != nil) {
				t.Errorf("%s: err=%v, want %v", s, err, wantErr)
			} else if err == nil && got != rangeLine(w) {
				t.Errorf("%s = %q, want %q", s, got, rangeLine(w))
			}
		}
	}
	for _, s := range []string{"2026-W2", "2026-W00", "2026-02", "$(id)", "2026-W02\n2026-W03"} {
		if got, err := weekRange(t, s); err == nil || got != "" {
			t.Errorf("%q: 출력=%q err=%v", s, got, err)
		}
	}
}

// 비운 채 돌리면 7일 창과 14일 창이 닫힌 가장 최근 주다. 예약 실행의 WEEK는 빈 문자열이다.
func TestWeekRangeDefaults(t *testing.T) {
	want := func() string {
		now := time.Now().UTC()
		return rangeLine(weekly.WeekOf(now.AddDate(0, 0, -14))) + rangeLine(weekly.WeekOf(now.AddDate(0, 0, -21)))
	}
	before := want()
	got, err := weekRange(t, "")
	if after := want(); err != nil || (got != before && got != after) {
		t.Errorf("출력 = %q, want %q (err=%v)", got, before, err)
	}
}

// collectSteps는 collect.yml의 세 단계를 차례로 실행하고 그 주의 기록과 실행 요약을 돌려준다.
// gh는 c.in에 있는 응답을 내고, 작업 폴더는 c.repo를 원격으로 둔 clone이다.
func collectSteps(t *testing.T, bin string, c *collectCase, old string) (weekly.Record, string) {
	t.Helper()
	fake := t.TempDir()
	writeFile(t, fake, "gh", `#!/usr/bin/env bash
[ -n "$GH_TOKEN" ] || exit 4
case "$*" in
*"/pulls?"*) cat "$GH_DATA/pulls.json" ;;
*/pulls/7/reviews*) cat "$GH_DATA/pr-7/reviews.json" ;;
*/issues/7/events*) cat "$GH_DATA/pr-7/events.json" ;;
*/pulls/7/comments*) cat "$GH_DATA/pr-7/comments.json" ;;
*"artifacts?name=reviewbot-result-pr7&"*)
  echo '[{"artifacts":[{"id":1,"expired":false,"created_at":"2026-01-06T11:46:40Z","workflow_run":{"repository_id":1,"head_repository_id":1}}]}]' ;;
*/artifacts/1/zip) cat "$GH_DATA"/pr-7/results/*/artifact.zip ;;
*) exit 1 ;;
esac
`)
	if err := os.Chmod(filepath.Join(fake, "gh"), 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	work, temp := filepath.Join(t.TempDir(), "work"), t.TempDir()
	// 리뷰한 커밋은 GitHub처럼 PR head로만 남긴다.
	c.repo.Git(collectNow, "update-ref", "refs/pull/7/head", c.review)
	c.repo.Git(collectNow, "branch", "-D", "pr")
	if msg, err := stdexec.Command("git", "clone", "--quiet", "--no-local", c.repo.Dir, work).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, msg)
	}
	for link, target := range map[string]string{
		filepath.Join(work, "scripts"): filepath.Join(root, "scripts"), filepath.Join(work, "rules"): filepath.Join(root, "rules"),
		filepath.Join(temp, "bin"): bin,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(work, "records"), 0o700); err != nil {
		t.Fatal(err)
	}
	if old != "" {
		writeFile(t, filepath.Join(work, "records"), "2026-W02.json", old)
	}
	summary := writeFile(t, temp, "summary", "")
	for _, step := range []struct{ name, env string }{
		{"모을 주 정하기", "WEEK=2026-W02"}, {"PR과 리뷰 결과 받기", "GH_TOKEN=x"}, {"주간 기록 만들기", "GH_TOKEN="},
	} {
		if err := runStep(t, collectWorkflow, "collect", step.name, work, step.env, "RUNNER_TEMP="+temp, "REPO=example/repo",
			"GH_DATA="+c.in, "GITHUB_STEP_SUMMARY="+summary, "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
	}
	rec, err := weekly.DecodeRecord([]byte(readSource(t, filepath.Join(temp, "records", "2026-W02.json"))), collectWeek)
	if err != nil {
		t.Fatal(err)
	}
	return rec, readSource(t, summary)
}

// 워크플로에 적힌 단계만으로 머지 7일 뒤와 14일 뒤 채점이 든 기록이 나온다.
func TestCollectWorkflowSteps(t *testing.T) {
	bin := buildReviewbot(t)
	c := newCollectCase(t)
	rec, summary := collectSteps(t, bin, c, "")
	if len(rec.PRs) != 1 || len(rec.PRs[0].Findings) != 1 {
		t.Fatalf("기록 = %+v", rec)
	}
	if pr := rec.PRs[0]; !isTrue(pr.Findings[0].Applied) || !isTrue(pr.Findings[0].Outdated) || pr.Followup == nil {
		t.Errorf("PR = %+v", pr)
	}
	if summary != "- 2026-W02: PR 1건, 봇 지적 1건, 14일 창이 열린 PR 0건\n" {
		t.Errorf("실행 요약 = %q", summary)
	}

	// main에 있는 기록의 지적은 받은 artifact에 없어도 남는다.
	c = newCollectCase(t)
	c.record(collectNow)
	c.artifact("1767700000-1", c.result("00000000000000bb"))
	rec, _ = collectSteps(t, bin, c, readSource(t, c.out))
	if len(rec.PRs) != 1 || len(rec.PRs[0].Findings) != 2 {
		t.Errorf("기존 기록과 합친 결과 = %+v", rec)
	}
}

// 예약 실행은 30일·90일 창이 닫힌 주를 더한다. artifact가 사라진 뒤라 main에 기록이 없는 주는 만들지 않는다.
func TestCollectWorkflowLateWeeks(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ago := func(days int) weekly.Week { return weekly.WeekOf(time.Now().UTC().AddDate(0, 0, -days)) }
	for name, tc := range map[string]struct {
		week    string
		records []int // 기록이 있는 주(며칠 전)
		want    func() (weeks, summary string)
	}{
		"기록이 있는 주만": {"", []int{97}, func() (string, string) {
			return rangeLine(ago(14)) + rangeLine(ago(21)) + rangeLine(ago(97)),
				fmt.Sprintf("- %s: main에 기록이 없어 30일·90일 채점을 건너뜀\n", ago(37))
		}},
		"둘 다": {"", []int{37, 97}, func() (string, string) {
			return rangeLine(ago(14)) + rangeLine(ago(21)) + rangeLine(ago(37)) + rangeLine(ago(97)), ""
		}},
		"주를 준 실행": {"2026-W02", []int{37, 97}, func() (string, string) { return rangeLine(collectWeek), "" }},
	} {
		t.Run(name, func(t *testing.T) {
			work, temp := t.TempDir(), t.TempDir()
			if err := os.Symlink(filepath.Join(root, "scripts"), filepath.Join(work, "scripts")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(filepath.Join(work, "records"), 0o700); err != nil {
				t.Fatal(err)
			}
			weeks, skipped := tc.want()
			for _, days := range tc.records {
				writeFile(t, filepath.Join(work, "records"), ago(days).String()+".json", "{}")
			}
			summary := writeFile(t, temp, "summary", "")
			if err := runStep(t, collectWorkflow, "collect", "모을 주 정하기", work,
				"WEEK="+tc.week, "RUNNER_TEMP="+temp, "GITHUB_STEP_SUMMARY="+summary); err != nil {
				t.Fatal(err)
			}
			if got := readSource(t, filepath.Join(temp, "weeks")); got != weeks {
				t.Errorf("주 = %q, want %q", got, weeks)
			}
			if got := readSource(t, summary); got != skipped {
				t.Errorf("실행 요약 = %q, want %q", got, skipped)
			}
		})
	}
}
