package netease

import (
	"errors"
	"net/http"
	"strings"
)

var ErrInvalidLoginCookie = errors.New("invalid NetEase login cookie")

type sessionCookie struct {
	header, musicA, musicU string
}

// NormalizeLoginCookie validates the entire header and returns the same
// normalized session that the search client uses for routing.
func NormalizeLoginCookie(raw string) (string, error) {
	cookie, err := parseSessionCookie(raw)
	if err != nil || cookie.musicU == "" {
		return "", ErrInvalidLoginCookie
	}
	return cookie.header, nil
}

func parseSessionCookie(raw string) (sessionCookie, error) {
	var result sessionCookie
	parts := strings.Split(raw, ";")
	var normalized []string
	for _, part := range parts {
		// Allow TOML line breaks between pairs, but not inside a pair.
		if part = strings.Trim(part, " \t\r\n"); part != "" {
			normalized = append(normalized, part)
		}
	}
	if len(normalized) == 0 {
		return result, nil
	}
	result.header = strings.Join(normalized, "; ")
	cookies, err := http.ParseCookie(result.header)
	if err != nil {
		return sessionCookie{}, ErrInvalidLoginCookie
	}
	seenLogin := false
	for _, cookie := range cookies {
		switch cookie.Name {
		case "MUSIC_U":
			if seenLogin {
				return sessionCookie{}, ErrInvalidLoginCookie
			}
			seenLogin = true
			result.musicU = cookie.Value
		case "MUSIC_A":
			result.musicA = cookie.Value
		}
	}
	return result, nil
}
