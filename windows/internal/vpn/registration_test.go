package vpn

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegistrationFallbackStages(t *testing.T) {
	valid := []byte(fmt.Sprintf(`{"config":{"peers":[{"public_key":"%s"}],"interface":{"addresses":{"v4":"172.16.0.2"}}}}`, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))))
	for _, bad := range []string{"<html>", `{"id":"test"}`, `{"config":{"peers":[]}}`, `{"id":"../invalid"}`, `null`} {
		n := 0
		stages := []registrationStage{
			{"direct", func(context.Context) ([]byte, error) { n++; return []byte(bad), nil }},
			{"system", func(context.Context) ([]byte, error) { n++; return nil, errors.New("private-address") }},
			{"relay", func(context.Context) ([]byte, error) { n++; return valid, nil }},
		}
		get := func(_ context.Context, id, token string) ([]byte, error) {
			if id != "test" {
				t.Fatal("invalid id")
			}
			return nil, errors.New("private-data")
		}
		reg, err := resolveRegistration(context.Background(), stages, get)
		if err != nil || n != 3 || !validRegistration(reg) {
			t.Fatalf("fallback failed for %s: %v", bad, err)
		}
		_, err = resolveRegistration(context.Background(), stages[:2], get)
		if err == nil || strings.Contains(err.Error(), "private") || !strings.Contains(err.Error(), "system") {
			t.Fatal("incorrect diagnostics")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := resolveRegistration(ctx, stages, get); !errors.Is(err, context.Canceled) || n != 5 {
			t.Fatal("continued after cancellation")
		}
	}
}

func TestRegistrationFreshKeysAndHTTPStatus(t *testing.T) {
	priv1, body1, err := newWARPRegPayload()
	if err != nil {
		t.Fatal(err)
	}
	priv2, body2, err := newWARPRegPayload()
	if err != nil {
		t.Fatal(err)
	}
	var m1, m2 map[string]any
	if json.Unmarshal(body1, &m1) != nil || json.Unmarshal(body2, &m2) != nil {
		t.Fatal("invalid payload JSON")
	}
	if priv1 == priv2 || m1["key"] == m2["key"] {
		t.Fatal("expected distinct X25519 keypairs across registration stages")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"errors":[{"message":"private-detail"}]}`))
	}))
	defer srv.Close()

	_, postErr := postRegURL(context.Background(), srv.URL, "", "", "", body1)
	var st httpStatusError
	if !errors.As(postErr, &st) || st.code != http.StatusUnauthorized {
		t.Fatalf("expected httpStatusError 401, got %v", postErr)
	}
	valid := []byte(fmt.Sprintf(`{"config":{"peers":[{"public_key":"%s"}],"interface":{"addresses":{"v4":"172.16.0.2"}}}}`, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32)))))
	stages := []registrationStage{
		{"direct", func(context.Context) ([]byte, error) { return nil, postErr }},
		{"relay", func(context.Context) ([]byte, error) { return valid, nil }},
	}
	_, idx, err := resolveRegistrationWithIndex(context.Background(), stages, nil)
	if err != nil || idx != 1 {
		t.Fatalf("expected winning stage 1, got idx=%d err=%v", idx, err)
	}
	_, _, err = resolveRegistrationWithIndex(context.Background(), stages[:1], nil)
	if err == nil || !strings.Contains(err.Error(), "direct: HTTP 401") || strings.Contains(err.Error(), "private-detail") {
		t.Fatalf("expected sanitized HTTP 401 error, got %v", err)
	}
}
