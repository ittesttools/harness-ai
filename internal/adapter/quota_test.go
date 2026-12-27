package adapter

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestQuotaReset(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		for _, used := range []int{31, 100} {
			data := fmt.Sprintf(`{"primary":{"used_percent":100.0,"resets_at":%d},"secondary":{"used_percent":%d,"resetsAt":%d}}
 {"type":"turn.failed","error":{"code":429,"message":"try again at 5:36 PM"}}`, now.Unix()+60, used, now.Unix()+120)
			_, err := decodeCLI(strings.NewReader(data), "codex", func(Delta) {})
			want := now.Add(time.Minute)
			if used == 100 {
				want = want.Add(time.Minute)
			}
			if !errors.Is(err, Quota) || !ResetAt(PublicError(err)).Equal(want) {
				t.Fatal(err, ResetAt(err))
			}
		}
		for _, s := range []string{"60", now.Add(time.Minute).UTC().Format(http.TimeFormat)} {
			if !retryAfter(s, now).Equal(now.Add(time.Minute)) {
				t.Fatal(s)
			}
		}
		for _, s := range []string{"-1", "691201", now.Add(-time.Hour).UTC().Format(http.TimeFormat)} {
			if !retryAfter(s, now).IsZero() {
				t.Fatal(s)
			}
		}
		at := time.Date(2026, 12, 27, 18, 0, 0, 0, time.FixedZone("locale", 3600))
		if got := textReset("try again at 5:36 PM", at); !got.Equal(at.Add(23*time.Hour + 36*time.Minute)) {
			t.Fatal(got)
		}
	})
}
