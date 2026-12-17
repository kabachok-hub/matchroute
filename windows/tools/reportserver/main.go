// A single local writer behind the operator's HTTPS reverse proxy.
// There is deliberately no read, list or download API.
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/support"
)

const retention = 7 * 24 * time.Hour
const capacity = 500

var filename = regexp.MustCompile(`^MR-[A-F0-9]{12}\.json$`)

type receiver struct {
	dir      string
	mu       sync.Mutex
	minute   int64
	requests int
}

// Caller holds mu. Never remove unrelated files or follow links.
func (s *receiver) purge(now time.Time) (int, error) {
	list, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, f := range list {
		if !filename.MatchString(f.Name()) || !f.Type().IsRegular() {
			continue
		}
		info, err := f.Info()
		if err != nil {
			return 0, err
		}
		if now.Sub(info.ModTime()) >= retention {
			if err := os.Remove(filepath.Join(s.dir, f.Name())); err != nil {
				return 0, err
			}
		} else {
			count++
		}
	}
	return count, nil
}
func (s *receiver) cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.purge(time.Now()); err != nil {
		log.Print("report cleanup failed")
	}
}
func (s *receiver) allow(now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Unix()/60 != s.minute {
		s.minute = now.Unix() / 60
		s.requests = 0
	}
	if s.requests >= 20 {
		return false
	}
	s.requests++
	return true
}
func (s *receiver) save(data []byte) (string, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.purge(time.Now())
	if err != nil || n >= capacity {
		return "", 503
	}
	var raw [6]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return "", 503
	}
	id := fmt.Sprintf("MR-%X", raw)
	path := filepath.Join(s.dir, id+".json")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", 503
	}
	_, err = file.Write(data)
	if closeErr := file.Close(); err != nil || closeErr != nil {
		os.Remove(path)
		return "", 503
	}
	return id, 201
}
func (s *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != support.Path || r.URL.RawQuery != "" {
		w.WriteHeader(404)
		return
	}
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	if typ, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ != "application/json" {
		w.WriteHeader(415)
		return
	}
	if !s.allow(time.Now()) {
		w.WriteHeader(429)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, support.MaxBytes))
	if err != nil {
		w.WriteHeader(413)
		return
	}
	var report support.Report
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&report) != nil || decoder.Decode(new(any)) != io.EOF || !report.Valid() {
		w.WriteHeader(400)
		return
	}
	clean, err := json.Marshal(report)
	if err != nil || len(clean) > support.MaxBytes {
		w.WriteHeader(413)
		return
	}
	id, code := s.save(clean)
	w.WriteHeader(code)
	if id != "" {
		io.WriteString(w, id)
	}
}
func main() {
	dir := flag.String("dir", "reports", "private report directory")
	flag.Parse()
	if err := os.MkdirAll(*dir, 0700); err != nil {
		log.Fatal(err)
	}
	s := &receiver{dir: *dir}
	s.cleanup()
	go func() {
		for range time.Tick(time.Hour) {
			s.cleanup()
		}
	}()
	srv := http.Server{Addr: "127.0.0.1:8787", Handler: s, ReadTimeout: 8 * time.Second, WriteTimeout: 12 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192}
	log.Fatal(srv.ListenAndServe())
}
