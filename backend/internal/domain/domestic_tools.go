package domain

import "strings"

type DomesticTool string

const (
	DomesticToolSearch DomesticTool = "search"
	DomesticToolFetch  DomesticTool = "fetch"
	DomesticToolOCR    DomesticTool = "ocr"
	DomesticToolASR    DomesticTool = "asr"
	DomesticToolTTS    DomesticTool = "tts"
)

func (t DomesticTool) DefaultPath() string {
	switch t {
	case DomesticToolSearch:
		return "/v1/tools/searc"
	case DomesticToolFetch, DomesticToolOCR, DomesticToolASR, DomesticToolTTS:
		return "/v1/tools/" + string(t)
	default:
		return ""
	}
}

type DomesticToolSetting struct {
	Path  string   `json:"path,omitempty"`
	Price *float64 `json:"price,omitempty"`
}

type DomesticToolConfig map[DomesticTool]DomesticToolSetting

// ValidDomesticToolPath accepts an absolute pathname containing URL-unreserved characters.
func ValidDomesticToolPath(path string) bool {
	if !strings.HasPrefix(path, "/") || strings.Contains(path, "//") {
		return false
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
		for _, c := range segment {
			isLetter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
			isDigit := c >= '0' && c <= '9'
			if !isLetter && !isDigit && !strings.ContainsRune("-._~", c) {
				return false
			}
		}
	}
	return true
}
