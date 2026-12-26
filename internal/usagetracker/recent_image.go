package usagetracker

import "regexp"

// imageEndpointRe matches the image-generation surfaces whose completed
// requests stay visible in recent activity without token counts — the same
// shape upstream's IMAGE_GENERATION_ENDPOINT matches, optional /api prefix
// included (upstream decolua/9router@d7e1bdabb).
var imageEndpointRe = regexp.MustCompile(`^(?:/api)?/v1/images/generations$`)
