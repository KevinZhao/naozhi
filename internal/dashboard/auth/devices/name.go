package devices

import "strings"

// Name says what a User-Agent is in words from fixed lists, so nothing the
// client sent is stored or shown.
func Name(ua string) string {
	name := pick(ua, "其他设备", [][2]string{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"},
		{"Windows", "Windows"}, {"Macintosh", "Mac"}, {"CrOS", "ChromeOS"}, {"Linux", "Linux"},
	})
	// The order matters: Edge names Chrome, and all of them name Safari. An
	// iOS home-screen app names none.
	browser := pick(ua, "", [][2]string{
		{"Edg", "Edge"}, {"CriOS/", "Chrome"}, {"Chrome/", "Chrome"},
		{"FxiOS/", "Firefox"}, {"Firefox/", "Firefox"}, {"Safari/", "Safari"},
	})
	if browser == "" {
		return name
	}
	return name + " · " + browser
}

func pick(ua, none string, words [][2]string) string {
	for _, w := range words {
		if strings.Contains(ua, w[0]) {
			return w[1]
		}
	}
	return none
}
