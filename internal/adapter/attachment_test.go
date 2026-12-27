package adapter

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const pngHead = "\x89PNG\r\n\x1a\n\x00\x01"

func TestImageType(t *testing.T) {
	t.Parallel()
	for data, want := range map[string]string{
		pngHead: "image/png", "\xff\xd8\xff\xe0\x00": "image/jpeg", "GIF89a\x01\x00\x01\x00": "image/gif", "RIFF\x10\x00\x00\x00WEBPVP8 ": "image/webp",
		"GIF89a è un formato": "", "BM\x00\x00": "", "%PDF-1.7\x00": "", "ID3\x03\x00": "", "<svg/>": "", "": "",
	} {
		if got := ImageType([]byte(data)); got != want {
			t.Errorf("%q: %q", data, got)
		}
	}
}

// Le CLI vere non partono: quelle finte copiano ciò che ricevono, dentro la gabbia.
func TestCLIImages(t *testing.T) {
	for _, test := range []struct{ id, events string }{
		{"codex", answer},
		{"claude", `echo '{"type":"result","result":"ciao"}'`},
		{"gemini", answer},
	} {
		out, work := t.TempDir(), t.TempDir()
		var files []Attachment
		for _, name := range []string{"1.png", "2.png"} {
			path := filepath.Join(work, name)
			if err := os.WriteFile(path, []byte(pngHead+name), 0600); err != nil {
				t.Fatal(err)
			}
			files = append(files, Attachment{"image/png", path})
		}
		path := script(t, "printf '%s\\n' \"$@\" > '"+out+"/args'\ncat > '"+out+"/stdin'\ncat 1.png 2.png > '"+out+"/viste'\n"+test.events)
		r := Request{Prompt: "guarda", Dir: work, Attachments: files}
		res, err := caged(t, test.id, path, 10*time.Second).Generate(t.Context(), r, nil)
		args, _ := os.ReadFile(out + "/args")
		stdin, _ := os.ReadFile(out + "/stdin")
		if test.id == "gemini" {
			if err == nil || !strings.Contains(err.Error(), "immagini") || len(args) > 0 {
				t.Fatal("allegato ignorato", err)
			}
			continue
		}
		if err != nil || res.Text != "ciao" {
			t.Fatal(test.id, res, err)
		}
		if seen, _ := os.ReadFile(out + "/viste"); string(seen) != pngHead+"1.png"+pngHead+"2.png" {
			t.Fatalf("%q", seen)
		}
		if _, err = os.Stat(files[0].Path); err != nil {
			t.Fatal("la cartella è di chi chiama", err)
		}
		if test.id == "codex" {
			if want := "-i\n" + files[0].Path + "\n-i\n" + files[1].Path + "\n--disable\n"; !strings.Contains(string(args), want) || string(stdin) != "guarda" {
				t.Fatal(string(args), string(stdin))
			}
			continue
		}
		var line struct {
			Type    string
			Message struct {
				Role    string
				Content []struct {
					Type, Text string
					Source     struct {
						Type, Data string
						Media      string `json:"media_type"`
					}
				}
			}
		}
		if json.Unmarshal(stdin, &line) != nil || line.Type != "user" || line.Message.Role != "user" || len(line.Message.Content) != 3 || !strings.Contains(string(args), "--input-format\nstream-json\n") {
			t.Fatal(string(args), string(stdin))
		}
		c := line.Message.Content
		if c[0].Text != "guarda" || c[2].Type != "image" || c[2].Source.Type != "base64" || c[2].Source.Media != "image/png" || c[2].Source.Data != base64.StdEncoding.EncodeToString([]byte(pngHead+"2.png")) {
			t.Fatal(string(stdin))
		}
	}
}

func TestOpenAIImage(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if errors.Is(err, os.ErrPermission) {
		t.Skip("la sandbox vieta l'ascolto su loopback")
	} else if err != nil {
		t.Fatal(err)
	}
	var body []byte
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		io.WriteString(w, sse)
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "1.png")
	if err = os.WriteFile(path, []byte(pngHead), 0600); err != nil {
		t.Fatal(err)
	}
	e := New(Options{ID: "x", Type: OpenAI, URL: "http://" + l.Addr().String(), Model: "m", Timeout: 5 * time.Second})
	if _, err = e.Generate(t.Context(), Request{Prompt: "guarda", Attachments: []Attachment{{"image/png", path}}}, nil); err != nil {
		t.Fatal(err)
	}
	var got struct {
		Messages []struct {
			Content []struct {
				Type, Text string
				Image      struct{ URL string } `json:"image_url"`
			}
		}
	}
	if json.Unmarshal(body, &got) != nil || len(got.Messages) != 1 || len(got.Messages[0].Content) != 2 {
		t.Fatal(string(body))
	}
	if c := got.Messages[0].Content; c[0].Text != "guarda" || c[1].Type != "image_url" || c[1].Image.URL != "data:image/png;base64,"+base64.StdEncoding.EncodeToString([]byte(pngHead)) {
		t.Fatal(string(body))
	}
}
