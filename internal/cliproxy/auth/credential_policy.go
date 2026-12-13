package auth

import (
	"strings"

	sdk "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

const (
	// CredentialPolicyMetadataKey stores the dispatch credential policy in Options.Metadata.
	CredentialPolicyMetadataKey = "credential_policy"
	// CredentialPolicyCodexAlphaSearchV1 selects credentials supported by Codex Alpha Search.
	CredentialPolicyCodexAlphaSearchV1 = sdk.CredentialPolicyCodexAlphaSearchV1

	// AttributeCodexAlphaSearch marks an opted-in Codex API key.
	AttributeCodexAlphaSearch = sdk.AttributeCodexAlphaSearch

	AuthKindAPIKey = sdk.AuthKindAPIKey
	AuthKindOAuth  = sdk.AuthKindOAuth
)

func (a *Auth) policyCredential() *sdk.Auth {
	if a == nil {
		return nil
	}
	view := &sdk.Auth{
		ID: a.ID, Index: a.Index, FileName: a.FileName, Prefix: a.Prefix, ProxyURL: a.ProxyURL,
		Provider: a.Provider, Metadata: a.Metadata, Attributes: a.Attributes, Runtime: a.Runtime,
		Status: sdk.Status(a.Status), Disabled: a.Disabled, Unavailable: a.Unavailable,
		StatusMessage: a.StatusMessage, LastError: sdkError(a.LastError), RefreshError: sdkError(a.LastRefreshError),
		NextRetryAfter: a.NextRetryAfter, NextRefreshAfter: a.NextRefreshAfter, LastRefreshedAt: a.LastRefreshedAt,
		CodexRefreshPatch: a.CodexRefreshPatch,
	}
	if a.Renewal != (sdk.RenewalSnapshot{}) {
		a.Renewal.Restore(view)
	}
	return view
}

func (a *Auth) AuthKind() string { return a.policyCredential().AuthKind() }

func credentialPolicyFromOptions(opts Options) string {
	if opts.Metadata == nil {
		return ""
	}
	policy, _ := opts.Metadata[CredentialPolicyMetadataKey].(string)
	return strings.TrimSpace(policy)
}

func credentialPolicyAllows(policy string, auth *Auth) bool {
	return sdk.CredentialPolicyAllows(policy, auth.policyCredential())
}
