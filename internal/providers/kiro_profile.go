package providers

// Public default CodeWhisperer profile ARNs (us-east-1), keyed by sign-in
// method. Used when a Builder ID / social account has no profileArn of its
// own. Mirrors decolua/9router open-sse/config/kiroConstants.js
// (KIRO_DEFAULT_PROFILE_ARNS, resolveDefaultProfileArn).
const (
	KiroDefaultProfileARNBuilderID = "arn:aws:codewhisperer:us-east-1:638616132270:profile/AAAACCCCXXXX"
	KiroDefaultProfileARNSocial    = "arn:aws:codewhisperer:us-east-1:699475941385:profile/EHGA3GRVQMUK"
)

// kiroAccountBoundAuth lists auth methods whose profile is tied to one account
// or token. The shared default ARN belongs to another account for these and
// makes CodeWhisperer answer 403, so they never fall back to it.
var kiroAccountBoundAuth = map[string]bool{
	"api_key":      true,
	"idc":          true,
	"external_idp": true,
}

// KiroEffectiveProfileARN returns the profileArn to send upstream for a
// connection. An explicit per-connection profileArn always wins. Otherwise
// account-bound auth sends nothing, and OAuth/social sign-ins fall back to the
// shared default for their method.
func KiroEffectiveProfileARN(authMethod, profileARN string) string {
	if profileARN != "" {
		return profileARN
	}
	if kiroAccountBoundAuth[authMethod] {
		return ""
	}
	return KiroDefaultProfileARN(authMethod)
}

// KiroDefaultProfileARN resolves the shared default profile for an auth method.
// Google and GitHub sign-ins use the social profile; everything else, Builder
// ID included, uses the Builder ID profile.
func KiroDefaultProfileARN(authMethod string) string {
	if authMethod == "google" || authMethod == "github" {
		return KiroDefaultProfileARNSocial
	}
	return KiroDefaultProfileARNBuilderID
}

// KiroTokenType mirrors upstream buildHeaders: API-key connections announce
// TokenType=API_KEY, enterprise IdP tokens EXTERNAL_IDP, everything else sends
// no TokenType at all. The chat and usage paths already send it; the live
// catalog refresh did not, so an API-key credential got 400 Invalid
// profileArn and silently fell back to the static catalog.
func KiroTokenType(authMethod string) string {
	switch authMethod {
	case "api_key":
		return "API_KEY"
	case "external_idp":
		return "EXTERNAL_IDP"
	default:
		return ""
	}
}

// KiroSendsProfileArn reports whether a request may send the stored
// profileArn for this auth method. An account-bound credential (API key, IdP,
// external IdP) carries an ARN that belongs to another account:
// CodeWhisperer answers 400 Invalid profileArn, which is what made the live
// catalog refresh silently fall back to the static registry
// (upstream decolua/9router#ba2bbd68).
func KiroSendsProfileArn(authMethod string) bool {
	return !kiroAccountBoundAuth[authMethod]
}

// KiroQServiceRegions are the regions the CodeWhisperer q.* host serves. A
// region outside this set must never reach the hostname: the host does not
// exist there, so the request NXDOMAINs and burns the retry ladder before the
// next surface is tried (upstream KIRO_SERVICE_REGIONS).
var KiroQServiceRegions = map[string]bool{"us-east-1": true, "eu-central-1": true}

// KiroCatalogRegion folds a region onto one the q.* host serves, falling back
// to us-east-1 for anything else.
func KiroCatalogRegion(region string) string {
	if KiroQServiceRegions[region] {
		return region
	}
	return "us-east-1"
}
