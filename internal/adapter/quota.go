package adapter

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ResetAt restituisce l'ora comunicata dal motore, se presente.
func ResetAt(err error) time.Time {
	var m *engineMessage
	if errors.As(err, &m) && m.code == Quota {
		return m.ResetAt
	}
	return time.Time{}
}

func validReset(t, now time.Time) time.Time {
	if t.After(now) && !t.After(now.Add(8*24*time.Hour)) {
		return t.UTC()
	}
	return time.Time{}
}

func retryAfter(s string, now time.Time) time.Time {
	if seconds, err := strconv.ParseUint(s, 10, 32); err == nil {
		return validReset(now.Add(time.Duration(seconds)*time.Second), now)
	}
	t, _ := http.ParseTime(s)
	return validReset(t, now)
}

// Codex scrive "try again at 5:36 PM", Claude "resets 3:45pm" o "resets Mon 12:00am".
var retryTime = regexp.MustCompile(`(?i)\b(?:try again at|resets(?: at)?)\s+(?:(sun|mon|tue|wed|thu|fri|sat)[a-z]*\s+)?(\d{1,2})(:\d{2})?\s*(am|pm)\b`)

// justPassed copre i testi troncati al minuto e una CLI lenta a uscire.
const justPassed = 5 * time.Minute

func textReset(s string, now time.Time) time.Time {
	m := retryTime.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}
	}
	minutes := m[3]
	if minutes == "" {
		minutes = ":00"
	}
	h, err := time.Parse("3:04PM", m[2]+minutes+strings.ToUpper(m[4]))
	if err != nil {
		return time.Time{}
	}
	// Si parte da ieri: poco dopo mezzanotte l'ora appena passata è di ieri.
	for day := now.Day() - 1; day <= now.Day()+7; day++ {
		t := time.Date(now.Year(), now.Month(), day, h.Hour(), h.Minute(), 0, 0, now.Location())
		if m[1] != "" && !strings.EqualFold(m[1], t.Weekday().String()[:3]) || !t.After(now.Add(-justPassed)) {
			continue
		}
		if !t.After(now) {
			t = now.Add(time.Minute)
		}
		return validReset(t, now)
	}
	return time.Time{}
}

// Le finestre possono trovarsi in un evento precedente all'errore.
type quotaHints struct{ full, other time.Time }

func (q *quotaHints) decode(d *json.Decoder, dst any) error {
	var raw json.RawMessage
	if err := d.Decode(&raw); err != nil {
		return err
	}
	if bytes.Contains(raw, []byte("resets")) {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			q.visit(v, time.Now())
		}
	}
	return json.Unmarshal(raw, dst)
}
func (q *quotaHints) visit(v any, now time.Time) {
	switch x := v.(type) {
	case []any:
		for _, child := range x {
			q.visit(child, now)
		}
	case map[string]any:
		for _, child := range x {
			q.visit(child, now)
		}
		// Claude annuncia anche le finestre ancora libere.
		if status, _ := x["status"].(string); strings.HasPrefix(status, "allowed") {
			return
		}
		dst := &q.other
		for _, key := range []string{"used_percent", "usedPercent"} {
			if used, ok := x[key].(float64); ok {
				if used < 100 {
					return
				}
				dst = &q.full
			}
		}
		for _, key := range []string{"resets_at", "resetsAt"} {
			var t time.Time
			switch a := x[key].(type) {
			case float64:
				t = time.Unix(int64(a), 0)
			case string:
				if n, err := strconv.ParseInt(a, 10, 64); err == nil {
					t = time.Unix(n, 0)
				} else {
					t, _ = time.Parse(time.RFC3339, a)
				}
			}
			if t = validReset(t, now); t.After(*dst) {
				*dst = t
			}
		}
	}
}
func (q quotaHints) apply(err error) error {
	if m, ok := err.(*engineMessage); ok && m.code == Quota {
		if !q.full.IsZero() {
			m.ResetAt = q.full
		} else if !q.other.IsZero() {
			m.ResetAt = q.other
		}
	}
	return err
}
