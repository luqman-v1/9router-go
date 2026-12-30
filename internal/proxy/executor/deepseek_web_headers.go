package executor

import (
	"time"
)

var deepSeekAPIHeaderOrder = []string{
	"content-length",
	"authorization",
	"accept-language",
	"user-agent",
	"content-type",
	"accept",
	"origin",
	"sec-fetch-site",
	"sec-fetch-mode",
	"sec-fetch-dest",
	"referer",
	"accept-encoding",
	"cookie",
	"priority",
}

func deepSeekAPIBaseHeaders(origin string) map[string]string {
	return map[string]string{
		"accept":          "*/*",
		"accept-encoding": "gzip, deflate",
		// The value Chrome itself serializes. The duplicated `;q=0.9;q=0.9`
		// this provider used to send is the constant every scripted client
		// copied from the same reference implementation — Chrome cannot even
		// produce it — so it reads as a badge that says scripted.
		"accept-language": "en-US,en;q=0.9",
		"content-type":    "application/json",
		// The referer of a logged-in client is the app page it stands on.
		// The calls that name a specific conversation override this with that
		// conversation's page; see deepSeekChatPageURL.
		"referer":        origin + "/",
		"sec-fetch-dest": "empty",
		"sec-fetch-mode": "cors",
		"sec-fetch-site": "same-origin",
		"user-agent":     deepSeekWebUserAgent,
		// The site's own client sends the fetch priority on every API call.
		// It is what a browser writes for a fetch it wants scheduled
		// promptly, and it is the last header before the cookie in the
		// captured order.
		"priority": "u=1, i",
	}
}

func deepSeekTimezoneOffsetSeconds() int {
	_, offsetSeconds := time.Now().Zone()
	return offsetSeconds
}

func deepSeekChatPageURL(origin, sessionID string) string {
	if sessionID == "" {
		return origin + "/"
	}
	return origin + "/a/chat/s/" + sessionID
}
