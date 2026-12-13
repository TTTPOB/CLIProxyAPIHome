package synthesizer

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	coreauth "github.com/router-for-me/CLIProxyAPIHome/internal/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPIHome/internal/config"
)

func TestSynthesizeAuthFileUsesPluginMultiAuthParser(t *testing.T) {
	now := time.Date(2026, time.June, 24, 12, 0, 0, 0, time.UTC)
	authDir := t.TempDir()
	fullPath := filepath.Join(authDir, "acme.json")
	parser := multiAuthParser{
		t: t,
		parseAuths: func(_ context.Context, req pluginapi.AuthParseRequest) ([]*coreauth.Auth, bool, error) {
			if req.Provider != "acme" || req.Path != fullPath || req.FileName != "acme.json" || len(req.RawJSON) == 0 {
				t.Fatalf("request = %+v, want file context", req)
			}
			return []*coreauth.Auth{
				{ID: "acme-a", Provider: "acme", Label: "A"},
				{ID: "acme-b", Provider: "acme", Label: "B"},
			}, true, nil
		},
	}

	auths, errSynthesize := SynthesizeAuthFile(&SynthesisContext{
		Config:           &config.Config{},
		AuthDir:          authDir,
		Now:              now,
		PluginAuthParser: parser,
	}, fullPath, []byte(`{"type":"acme","excluded_models":["skip-me"]}`))
	if errSynthesize != nil {
		t.Fatalf("SynthesizeAuthFile() error = %v", errSynthesize)
	}

	if len(auths) != 2 {
		t.Fatalf("len(auths) = %d, want 2", len(auths))
	}
	for index, auth := range auths {
		if auth == nil {
			t.Fatalf("auths[%d] = nil", index)
		}
		if !auth.CreatedAt.Equal(now) || !auth.UpdatedAt.Equal(now) {
			t.Fatalf("auths[%d] timestamps = %s/%s, want %s", index, auth.CreatedAt, auth.UpdatedAt, now)
		}
		if auth.Attributes["path"] != fullPath || auth.Attributes["source"] != fullPath {
			t.Fatalf("auths[%d] path/source attrs = %+v, want %s", index, auth.Attributes, fullPath)
		}
		if auth.Attributes["excluded_models"] != "skip-me" || auth.Attributes["auth_kind"] != "oauth" {
			t.Fatalf("auths[%d] excluded attrs = %+v, want skip-me oauth", index, auth.Attributes)
		}
	}
	if auths[0].ID != "acme-a" || auths[1].ID != "acme-b" {
		t.Fatalf("auth ids = %q/%q, want acme-a/acme-b", auths[0].ID, auths[1].ID)
	}
}

type multiAuthParser struct {
	t          *testing.T
	parseAuths func(context.Context, pluginapi.AuthParseRequest) ([]*coreauth.Auth, bool, error)
}

func (p multiAuthParser) ParseAuth(ctx context.Context, req pluginapi.AuthParseRequest) (*coreauth.Auth, bool, error) {
	p.t.Helper()
	p.t.Fatalf("ParseAuth(%+v) called, want ParseAuths", req)
	return nil, false, nil
}

func (p multiAuthParser) ParseAuths(ctx context.Context, req pluginapi.AuthParseRequest) ([]*coreauth.Auth, bool, error) {
	p.t.Helper()
	return p.parseAuths(ctx, req)
}

func TestKimiAICredentialProvider(t *testing.T) {
	for _, tc := range []struct{ raw, provider string }{
		{`{"type":"kimi","access_token":"fixture"}`, "kimi"},
		{`{"type":"kimi-ai","access_token":"fixture"}`, "kimi-ai"},
		{`{"type":"kimi","domain":"kimi.ai","access_token":"fixture"}`, "kimi-ai"},
		{`{"type":"kimi","base_url":"https://api.kimi.ai/coding","access_token":"fixture"}`, "kimi-ai"},
	} {
		auths, errSynthesize := SynthesizeAuthFile(&SynthesisContext{}, "kimi-fixture.json", []byte(tc.raw))
		if errSynthesize != nil || len(auths) != 1 || auths[0].Provider != tc.provider {
			t.Fatalf("provider for %s = %+v, error = %v", tc.raw, auths, errSynthesize)
		}
	}
}

func TestGeminiOAuthFileUsesPluginAndKeepsAliasDefaults(t *testing.T) {
	for _, kind := range []string{"gemini", "gemini-cli"} {
		t.Run(kind, func(t *testing.T) {
			body := []byte(`{"type":"` + kind + `","model-aliases":[{"name":"actual","alias":"public"}]}`)
			if auths, err := SynthesizeAuthFile(&SynthesisContext{}, "file.json", body); err != nil || len(auths) != 0 {
				t.Fatalf("created a credential without a required plugin: count=%d err=%v", len(auths), err)
			}
			parser := multiAuthParser{t: t, parseAuths: func(_ context.Context, req pluginapi.AuthParseRequest) ([]*coreauth.Auth, bool, error) {
				if req.Provider != "gemini-cli" {
					t.Fatalf("plugin provider = %q", req.Provider)
				}
				return []*coreauth.Auth{{ID: "plugin", Provider: req.Provider, Attributes: map[string]string{"model_aliases": `[{"name":"default","alias":"public"}]`}}}, true, nil
			}}
			auths, err := SynthesizeAuthFile(&SynthesisContext{PluginAuthParser: parser}, "file.json", body)
			if err != nil || len(auths) != 1 {
				t.Fatalf("count=%d err=%v", len(auths), err)
			}
			attrs := auths[0].Attributes
			local, defaults := sdk.OAuthModelAliasesFromAttributes(attrs), sdk.PluginOAuthModelAliasesFromAttributes(attrs)
			if len(local) != 1 || local[0].Name != "actual" || len(defaults) != 1 || defaults[0].Name != "default" {
				t.Fatal("credential alias did not override the preserved plugin default")
			}
		})
	}
}
