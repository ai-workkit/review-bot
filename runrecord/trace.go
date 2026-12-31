package runrecord

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ai-workkit/bot-record/otelrecord"
	"github.com/ai-workkit/bot-record/record"
)

// Review는 실행 하나가 리뷰한 자리다.
type Review struct {
	Repository string
	PRNumber   int
	SHA        string
}

// Traces는 record.Run JSON Lines에서 커밋별 trace id를 구한다. `botrecord-emit -batch`로 보낸 trace와 같다.
// 같은 커밋을 여러 번 리뷰했으면 id가 여럿이다. PR 번호가 없는 실행(정답 사례)은 건너뛴다.
func Traces(r io.Reader) (map[Review][]string, error) {
	out := map[Review][]string{}
	in := bufio.NewReader(r)
	for n := 1; ; n++ {
		line, err := in.ReadBytes('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			if err := addTrace(out, line); err != nil {
				return nil, fmt.Errorf("%d번째 줄: %w", n, err)
			}
		}
		if err != nil {
			return out, nil
		}
	}
}

func addTrace(out map[Review][]string, line []byte) error {
	r, err := record.DecodeRun(bytes.NewReader(line))
	if err != nil {
		return errors.New("record.Run으로 해석할 수 없다")
	}
	if err := r.Validate(nil); err != nil {
		return withoutValues(err)
	}
	pr, ok := r.Attrs[record.PRNumber].(int64)
	if r.Attrs[record.BotID] != botID || !ok {
		return nil
	}
	repository, _ := r.Attrs[record.Repository].(string)
	sha, _ := r.Attrs[record.ReviewSHA].(string)
	k, id := Review{Repository: repository, PRNumber: int(pr), SHA: sha}, otelrecord.StableTraceID(r).String()
	if !slices.Contains(out[k], id) {
		out[k] = append(out[k], id)
	}
	return nil
}
