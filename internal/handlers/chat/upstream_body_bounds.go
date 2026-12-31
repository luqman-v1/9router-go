package chat

// Upstream response body size caps for chat/catalog/system lanes (#3175).
// Declared as vars so tests can verify over-cap rejection without large allocations.
var (
	antigravityProjectMaxResponse int64 = 4 << 20 // 4 MiB JSON project/onboarding payload
	changelogMaxResponse          int64 = 4 << 20 // 4 MiB CHANGELOG.md fallback
	liveCatalogMaxResponse        int64 = 8 << 20 // 8 MiB live model catalog JSON
)
