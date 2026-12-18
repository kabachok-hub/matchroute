package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/YUNGSLXRD/fnport/windows/internal/vpn"
)

const remoteDomainListURL = "https://raw.githubusercontent.com/kabachok-hub/matchroute/main/docs/domain-lists.json"

type remoteDomainBundle struct {
	Version    int                 `json:"version"`
	UpdatedAt  string              `json:"updated_at,omitempty"`
	Categories map[string][]string `json:"categories,omitempty"`
}

var allowedRemoteCategories = map[string]bool{
	"youtube":   true,
	"telegram":  true,
	"twitch":    true,
	"ai":        true,
	"steam":     true,
	"spotify":   true,
	"bypass_ru": true,
}

var remoteDomains = struct {
	mu         sync.RWMutex
	once       sync.Once
	categories map[string][]string
	updatedAt  string
	total      int
}{}

func domainListsPath() string {
	if isPrivatePreview() {
		return previewStatePath("domain-lists.json")
	}
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		return ""
	}
	return filepath.Join(dir, "MatchRoute", "domain-lists.json")
}

func loadRemoteDomainsCached() {
	remoteDomains.once.Do(func() {
		p := domainListsPath()
		if p == "" {
			return
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return
		}
		bundle, count, err := parseRemoteDomainBundle(raw)
		if err != nil || count == 0 {
			return
		}
		setRemoteDomainBundle(bundle, count)
	})
}

func matchRemoteCategoryDomain(category, host string) bool {
	if host == "" {
		return false
	}
	loadRemoteDomainsCached()
	remoteDomains.mu.RLock()
	domains := remoteDomains.categories[category]
	remoteDomains.mu.RUnlock()
	if len(domains) == 0 {
		return false
	}
	return vpn.MatchDomain(host, domains)
}

func remoteDomainsSummary() (int, string) {
	loadRemoteDomainsCached()
	remoteDomains.mu.RLock()
	defer remoteDomains.mu.RUnlock()
	return remoteDomains.total, remoteDomains.updatedAt
}

func setRemoteDomainBundle(bundle remoteDomainBundle, total int) {
	remoteDomains.mu.Lock()
	remoteDomains.categories = bundle.Categories
	remoteDomains.updatedAt = bundle.UpdatedAt
	remoteDomains.total = total
	remoteDomains.mu.Unlock()
}

func parseRemoteDomainBundle(raw []byte) (remoteDomainBundle, int, error) {
	if len(raw) > 512<<10 {
		return remoteDomainBundle{}, 0, errors.New("файл списков доменов слишком большой")
	}
	var rawBundle remoteDomainBundle
	if err := json.Unmarshal(raw, &rawBundle); err != nil {
		return remoteDomainBundle{}, 0, errors.New("не удалось прочитать JSON базы доменов")
	}
	if rawBundle.Version != 0 && rawBundle.Version != 1 {
		return remoteDomainBundle{}, 0, fmt.Errorf("неподдерживаемая версия базы доменов: %d", rawBundle.Version)
	}
	cleaned := make(map[string][]string)
	total := 0
	for cat, list := range rawBundle.Categories {
		key := strings.ToLower(strings.TrimSpace(cat))
		if !allowedRemoteCategories[key] {
			continue
		}
		seen := make(map[string]bool)
		var out []string
		for _, item := range list {
			d := vpn.CleanDomain(item)
			if d == "" || seen[d] {
				continue
			}
			seen[d] = true
			out = append(out, d)
			total++
		}
		if len(out) > 0 {
			cleaned[key] = out
		}
	}
	if total == 0 {
		return remoteDomainBundle{}, 0, errors.New("в базе не найдено ни одного корректного домена")
	}
	return remoteDomainBundle{
		Version:    1,
		UpdatedAt:  strings.TrimSpace(rawBundle.UpdatedAt),
		Categories: cleaned,
	}, total, nil
}

func fetchAndUpdateRemoteDomains(ctx context.Context, rawURL, cachePath string) (remoteDomainBundle, int, error) {
	if rawURL == "" {
		rawURL = remoteDomainListURL
	}
	if cachePath == "" {
		cachePath = domainListsPath()
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return remoteDomainBundle{}, 0, err
	}
	req.Header.Set("User-Agent", "MatchRoute/"+version)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
	if err != nil {
		return remoteDomainBundle{}, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return remoteDomainBundle{}, 0, fmt.Errorf("HTTP %d при загрузке базы доменов", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (512<<10)+1))
	if err != nil {
		return remoteDomainBundle{}, 0, err
	}
	if len(raw) > 512<<10 {
		return remoteDomainBundle{}, 0, fmt.Errorf("база доменов больше 512 КБ")
	}
	bundle, total, err := parseRemoteDomainBundle(raw)
	if err != nil {
		return remoteDomainBundle{}, 0, err
	}
	if cachePath != "" {
		if err := storeDomainBundle(cachePath, bundle); err != nil {
			return remoteDomainBundle{}, 0, fmt.Errorf("база доменов не сохранена: %w", err)
		}
	}
	loadRemoteDomainsCached()
	setRemoteDomainBundle(bundle, total)
	return bundle, total, nil
}

func storeDomainBundle(path string, bundle remoteDomainBundle) error {
	data, err := json.Marshal(bundle)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".domains-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}
