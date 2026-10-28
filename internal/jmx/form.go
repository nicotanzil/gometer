package jmx

import (
	"net/url"
	"strings"
)

// Apache HttpClient's form encoding preserves '*' and escapes '~'.
func formEscape(value string) string {
	return strings.NewReplacer("%2A", "*", "~", "%7E").Replace(url.QueryEscape(value))
}
