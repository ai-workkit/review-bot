package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"

	"github.com/ai-workkit/review-bot/runrecord"
	"github.com/ai-workkit/review-bot/score"
)

const maxRunsBytes = 20 << 20

// scoreLine은 bot-record의 botrecord-score가 읽는 한 줄이다. 지적의 위치와 커밋은 넣지 않는다.
type scoreLine struct {
	TraceID string `json:"trace_id"`
	Name    string `json:"name"`
	Value   bool   `json:"value"`
	Subject string `json:"subject"` // 한 실행의 지적을 구분하는 값. botrecord-score가 id를 만들 때만 쓴다
}

// runExport는 채점 결과의 봇 지적을 Langfuse Score 입력으로 바꾼다. 하나라도 어느 실행의 지적인지 모르면 쓰지 않는다.
func runExport(args []string, stdout, stderr io.Writer) int {
	fl := flag.NewFlagSet("score export", flag.ContinueOnError)
	reportPath := fl.String("report", "", "score merged나 score outdated의 결과")
	runsPath := fl.String("runs", "", "실행 기록 JSON Lines 파일")
	outPath := fl.String("out", "", "결과 JSON Lines 파일(없으면 stdout)")
	stderr, ok := parseArgs(fl, args, stderr)
	if !ok || fl.NArg() > 0 || *reportPath == "" || *runsPath == "" {
		say(stderr, usage)
		return exitUsage
	}
	data, code, err := readLimited(*reportPath, maxResultBytes)
	if err != nil {
		say(stderr, err)
		return code
	}
	var rep score.Report
	if err := decodeStrict(data, &rep); err != nil || rep.Version != score.ReportVersion ||
		(rep.Name != score.AppliedBeforeMerge && rep.Name != score.Outdated7d) {
		say(stderr, "--report: score merged나 outdated의 결과가 아니다")
		return exitInput
	}
	if data, code, err = readLimited(*runsPath, maxRunsBytes); err != nil {
		say(stderr, err)
		return code
	}
	traces, err := runrecord.Traces(bytes.NewReader(data))
	if err != nil {
		say(stderr, "--runs의", err)
		return exitInput
	}
	lines, skipped, err := scoreLines(rep, traces)
	if err != nil {
		say(stderr, err)
		return exitInput
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			say(stderr, err)
			return exitUsage
		}
	}
	if *outPath == "" {
		_, err = stdout.Write(buf.Bytes())
	} else {
		err = writeFileAtomic(*outPath, buf.Bytes())
	}
	if err != nil {
		say(stderr, err)
		return exitUsage
	}
	say(stderr, fmt.Sprintf("%d건을 내보냄. 사람 댓글 %d건, 판정 불가 %d건은 뺌", len(lines), skipped.human, skipped.undecidable))
	return exitOK
}

type skippedScores struct{ human, undecidable int }

func scoreLines(rep score.Report, traces map[runrecord.Review][]string) ([]scoreLine, skippedScores, error) {
	var out []scoreLine
	var skipped skippedScores
	seen := map[[2]string]bool{} // trace와 지적 id
	for i, s := range rep.Scores {
		fail := func(msg string) ([]scoreLine, skippedScores, error) {
			return nil, skipped, fmt.Errorf("%d번째 채점: %s", i+1, msg)
		}
		if s.Name != rep.Name || s.FindingID == "" || (s.Author != score.Bot && s.Author != score.Human) ||
			(s.Value == nil) != (s.Undecidable != "") {
			return fail("이름, 지적 id, 작성 주체, 값 중 맞지 않는 것이 있다")
		}
		// 사람 댓글은 봇 실행의 결과가 아니다.
		if s.Author == score.Human {
			skipped.human++
			continue
		}
		if s.Value == nil {
			skipped.undecidable++
			continue
		}
		ids := traces[runrecord.Review{Repository: rep.Repository, PRNumber: rep.PRNumber, SHA: s.ReviewSHA}]
		switch {
		case len(ids) == 0:
			return fail("리뷰한 커밋의 실행 기록이 없다")
		case len(ids) > 1:
			return fail("리뷰한 커밋의 실행 기록이 둘 이상이다. 지적을 낸 실행만 남긴 파일을 준다")
		}
		if key := [2]string{ids[0], s.FindingID}; seen[key] {
			return fail("같은 지적의 채점이 둘이다")
		} else {
			seen[key] = true
		}
		out = append(out, scoreLine{TraceID: ids[0], Name: s.Name, Value: *s.Value, Subject: s.FindingID})
	}
	return out, skipped, nil
}
