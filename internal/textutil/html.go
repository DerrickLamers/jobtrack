// Package textutil converts HTML to readable plain text.
package textutil

import (
	"html"
	"regexp"
	"strings"
)

var (
	reDropBlocks = regexp.MustCompile(`(?is)<(script|style|head|noscript|svg|template)\b[^>]*>.*?</(?:script|style|head|noscript|svg|template)>`)
	reComments   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reListItem   = regexp.MustCompile(`(?i)<li\b[^>]*>`)
	reHeadingEnd = regexp.MustCompile(`(?i)</h[1-6]\s*>`)
	reHeading    = regexp.MustCompile(`(?i)<h[1-6]\b[^>]*>`)
	reBreaks     = regexp.MustCompile(`(?i)<\s*(?:br|hr)\b[^>]*>|</\s*(?:p|div|tr|li|ul|ol|section|article|table|blockquote|header|footer)\s*>`)
	reTags       = regexp.MustCompile(`<[^>]+>`)
	reSpaces     = regexp.MustCompile(`[ \t\x{00a0}]+`)
	reBlankLines = regexp.MustCompile(`\n\s*\n(?:\s*\n)+`)
	reBulletGap  = regexp.MustCompile(`(•[^\n]*)\n\n• `)
)

// HTMLToText turns HTML into plain text, keeping paragraphs, headings and bullet lists.
func HTMLToText(s string) string {
	s = reDropBlocks.ReplaceAllString(s, "")
	s = reComments.ReplaceAllString(s, "")
	s = reHeading.ReplaceAllString(s, "\n\n")
	s = reHeadingEnd.ReplaceAllString(s, "\n")
	s = reListItem.ReplaceAllString(s, "\n• ")
	s = reBreaks.ReplaceAllString(s, "\n")
	s = reTags.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	s = strings.ReplaceAll(s, "\r", "")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(reSpaces.ReplaceAllString(l, " "))
	}
	s = strings.Join(lines, "\n")
	s = reBlankLines.ReplaceAllString(s, "\n\n")
	for reBulletGap.MatchString(s) { // no blank lines between list items
		s = reBulletGap.ReplaceAllString(s, "$1\n• ")
	}
	return strings.TrimSpace(s)
}
