package media

// Upstream response body size caps for media lanes (#3175).
// Declared as vars so tests can verify over-cap rejection without large allocations.
var (
	antigravitySearchMaxResponse int64 = 16 << 20 // 16 MiB JSON search/grounding payload
	elevenLabsMusicMaxResponse   int64 = 64 << 20 // 64 MiB generated audio
	nvidiaTTSMaxResponse         int64 = 32 << 20 // 32 MiB generated audio
)
