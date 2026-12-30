package providers

import "strings"

// The Kimi credential split (upstream decolua/9router 107ee2be): Kimi Code
// keys are issued on api.kimi.com and always start with sk-kimi-; any other
// API key is a Moonshot platform key and must reach api.moonshot.ai, whose
// coding endpoint rejects it.
const (
	KimiCodeAPIKeyPrefix  = "sk-kimi-"
	KimiPlatformBaseURL   = "https://api.moonshot.ai"
	KimiPlatformModelsURL = KimiPlatformBaseURL + "/v1/models"
)

// IsKimiPlatformAPIKeyShape reports whether an API key's shape is a Moonshot
// platform key rather than a Kimi Code key. Callers that can see the
// connection's authType must still gate on it: an OAuth access token never
// routes to the platform, no matter its shape.
func IsKimiPlatformAPIKeyShape(apiKey string) bool {
	return apiKey != "" && !strings.HasPrefix(apiKey, KimiCodeAPIKeyPrefix)
}
