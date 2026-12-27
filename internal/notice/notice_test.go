package notice

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type fake chan string

func (f fake) Notify(_ context.Context, title, _ string) error {
	f <- title
	return errors.New("non mostrato")
}

func TestCenter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		got := make(fake, 10)
		c := &Center{To: got, Wants: func(e string) bool { return e != Job }}
		send := func(want int) {
			t.Helper()
			c.Send(Quota, "codex", "a", "")
			c.Send(Quota, "claude", "b", "")
			c.Send(Job, "x", "mai", "")
			synctest.Wait()
			if len(got) != want {
				t.Fatal(len(got), want)
			}
			for len(got) > 0 {
				if <-got == "mai" {
					t.Fatal("evento non voluto")
				}
			}
		}
		send(2)
		time.Sleep(59 * time.Minute)
		send(0)
		time.Sleep(time.Minute)
		send(2)
	})
}

// Il testo resta un argomento anche se sembra codice o marcatura.
func TestArgs(t *testing.T) {
	evil := `" & (do shell script "id") & "`
	args := macArgs("t", evil)
	if args[len(args)-1] != evil || slices.ContainsFunc(args[:len(args)-1], func(a string) bool { return strings.Contains(a, "shell") }) {
		t.Fatal(args)
	}
	args = linuxArgs("-t", "<b>x")
	if !slices.Equal(args[1:], []string{"--", "-t", "&lt;b&gt;x"}) {
		t.Fatal(args)
	}
}
