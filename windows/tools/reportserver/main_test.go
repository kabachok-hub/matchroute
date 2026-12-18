package main

import (
	"fmt"
	"github.com/YUNGSLXRD/fnport/windows/internal/support"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExpandedReceiver(t *testing.T) {
	s := receiver{dir: t.TempDir()}
	good := `{"Version":"v0.10.2","CurrentRegion":{"UserRegion":"AUTO","PartyRegion":"NA","BestRegion":"ME"},"RelayIn":11,"RelayOut":9,"LogState":"читается","Selection":{"Relay":"проверен","Masque":{"Sent":30,"Received":29}},"Events":[{"Attempt":1,"Site":"DE","Mode":"КБ","Region":"EU","Stage":"Ошибка входа","FailedAt":"переход в игру","Route":"MASQUE","Evidence":"UDP не замечен","Repair":true}]}`
	for _, token := range []string{"", "AUTO", "DE", "ME", "NA", "КБ", "EU", "переход в игру", "проверен", "UDP не замечен"} {
		body := good
		want := 201
		if token != "" {
			body = strings.Replace(body, token, "private", 1)
			want = 400
		}
		r := httptest.NewRequest("POST", support.Path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s got %d", token, w.Code)
		}
	}
}
func TestReceiver(t *testing.T) {
	s := receiver{dir: t.TempDir()}
	post := func(body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", support.Path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	data := `{"Version":"v0.9.1-rc3","Events":[{"Stage":"Вход подтверждён","Route":"WARP","RTT":59}]}`
	w := post(data)
	if w.Code != 201 || !filename.MatchString(w.Body.String()+".json") {
		t.Fatal(w.Code)
	}
	path := filepath.Join(s.dir, w.Body.String()+".json")
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), "59") {
		t.Fatal(err)
	}
	for _, bad := range []string{strings.Replace(data, "WARP", "private", 1), strings.Replace(data, "RTT", "Secret", 1), data + data, "null"} {
		if post(bad).Code != 400 {
			t.Fatal("invalid field accepted")
		}
	}
	if post(strings.Repeat("x", support.MaxBytes+1)).Code != 413 {
		t.Fatal("payload too large")
	}
	old := time.Now().Add(-retention - time.Minute)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	s.cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("expired file retained")
	}
	for range 20 {
		post("null")
	}
	if post(data).Code != 429 {
		t.Fatal("rate limit")
	}
}
func TestStorageFull(t *testing.T) {
	s := receiver{dir: t.TempDir()}
	for i := range capacity {
		if err := os.WriteFile(filepath.Join(s.dir, fmt.Sprintf("MR-%012X.json", i)), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, code := s.save([]byte("{}")); code != 503 {
		t.Fatal(code)
	}
}
