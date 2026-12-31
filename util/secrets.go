package util

import (
	"bytes"
	"io"
	"regexp"
)

// secretRes find what a log must not have, as people publish theirs with a bug report: keys and passwords in addresses,
// headers and Go's maps ("api_key:[...]"), cookies, the passkey in the address of a private tracker, and the password in the one of a proxy.
// An address in a parameter of a request to Elementum is escaped.
var secretRes = []*regexp.Regexp{
	regexp.MustCompile(`(?i)((?:\b|%[0-9a-f]{2})(?:(?:api_?|auth_?|rss_?|pass_?)key|access_token|refresh_token|token|torrent_?pass|password|authorization))(["']?(?:[=:]|%3[ad])\s*\[?["']?(?:(?:basic|bearer)\s+)?)[^\s&"'\]]+()`),
	regexp.MustCompile(`(?i)(\b(?:set-)?cookie)(["']?[=:]\s*\[?["']?)[^"'\]|\r\n]+()`),
	regexp.MustCompile(`(?i)(%[0-9a-f]{2}cookie)(%3d)[^\s&"]+()`),
	regexp.MustCompile(`(?i)(/|%2f)()[0-9a-z]{20,}((?:/|%2f)announce)`),
	regexp.MustCompile(`(://[^\s/@:"]*:)()[^\s/@"]+(@)`),
}

// secretMarks are parts of what secretRes find. Looking for them is much faster, and few lines have one.
var secretMarks = [][]byte{
	[]byte("ey"), []byte("EY"), []byte("oken"), []byte("OKEN"), []byte("ass"), []byte("ASS"), []byte("uthoriz"), []byte("UTHORIZ"),
	[]byte("ookie"), []byte("OOKIE"), []byte("announce"), []byte("@"),
}

// HideSecrets replaces keys and passwords with ***.
func HideSecrets(text []byte) []byte {
	for _, mark := range secretMarks {
		if bytes.Contains(text, mark) {
			for _, re := range secretRes {
				text = re.ReplaceAll(text, []byte("$1$2***$3"))
			}
			break
		}
	}
	return text
}

// SecretsHider is a writer that hides the secrets of the lines written to it. Each call has to have whole lines.
type SecretsHider struct{ io.Writer }

func (h SecretsHider) Write(lines []byte) (int, error) {
	if _, err := h.Writer.Write(HideSecrets(lines)); err != nil {
		return 0, err
	}
	return len(lines), nil // the caller must not see that fewer were written
}
