package runrecord

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/ai-workkit/bot-record/record"

	"github.com/ai-workkit/review-bot/model"
)

func TestTraces(t *testing.T) {
	line := func(change func(*record.Run)) string {
		t.Helper()
		at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		r, err := ModelRun(valid(), model.Run{
			Stage: "finder", Status: "success", Provider: "p", RequestModel: "m", PromptVersion: "p1", RuleVersion: "r1",
			StartedAt: at, EndedAt: at.Add(time.Second), Calls: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(&r)
		}
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	key := Review{Repository: "example/repo", PRNumber: 7, SHA: "deadbeef"}

	// 같은 줄이 둘이어도 실행은 하나다. 다른 봇과 정답 사례의 실행은 리뷰가 아니다.
	got, err := Traces(strings.NewReader(strings.Join([]string{
		line(nil), "", line(nil),
		line(func(r *record.Run) { r.Attrs[record.BotID] = "other-bot" }),
		line(func(r *record.Run) { delete(r.Attrs, record.PRNumber) }),
	}, "\n")))
	if err != nil || len(got) != 1 || len(got[key]) != 1 {
		t.Errorf("traces = %v, err = %v", got, err)
	}

	// 다시 리뷰한 실행은 따로 센다.
	got, err = Traces(strings.NewReader(line(nil) + "\n" + line(func(r *record.Run) { r.Start = r.Start.Add(-time.Second) }) + "\n"))
	if err != nil || len(got[key]) != 2 {
		t.Errorf("traces = %v, err = %v", got, err)
	}

	// 보낼 때 거부될 기록의 trace id를 돌려주지 않는다. 값은 오류에 적지 않는다.
	_, err = Traces(strings.NewReader(line(nil) + "\n" + line(func(r *record.Run) { r.Attrs[record.Trigger] = fakeSecret })))
	if err == nil || !strings.HasPrefix(err.Error(), "2번째 줄: ") || strings.Contains(err.Error(), "sk-fake") {
		t.Errorf("err = %v", err)
	}
}
