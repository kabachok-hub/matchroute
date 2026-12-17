package vpn

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
