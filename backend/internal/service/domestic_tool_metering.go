package service

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/tidwall/gjson"
)

// DomesticToolRequestUsage estimates usage from actual input data. Zero means
// the quantity has to come from the upstream response.
func DomesticToolRequestUsage(tool domain.DomesticTool, contentType string, body []byte, query url.Values) (quantity float64, auditText string) {
	switch tool {
	case domain.DomesticToolSearch:
		return 1, strings.Join(domesticToolInputTexts(contentType, body, query, "query", "q", "queries", "input"), "\n")
	case domain.DomesticToolFetch:
		return 1, ""
	case domain.DomesticToolOCR:
		return domesticToolImagePages(contentType, body), ""
	case domain.DomesticToolASR:
		if duration := domesticToolWAVDuration(bytes.NewReader(body)); duration > 0 {
			return duration, ""
		}
		mediaType, params, _ := mime.ParseMediaType(contentType)
		if mediaType == "multipart/form-data" && params["boundary"] != "" {
			reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			for {
				part, err := reader.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					return 0, ""
				}
				if part.FileName() != "" {
					duration := domesticToolWAVDuration(part)
					if duration <= 0 {
						return 0, ""
					}
					quantity += duration
				}
				_ = part.Close()
			}
		}
		return quantity, ""
	case domain.DomesticToolTTS:
		texts := domesticToolInputTexts(contentType, body, query, "input", "text", "prompt")
		if len(texts) == 1 {
			return float64(utf8.RuneCountInString(texts[0])), texts[0]
		}
		return 0, strings.Join(texts, "\n")
	}
	return 0, ""
}

func domesticToolImagePages(contentType string, body []byte) float64 {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	isImage := func(data []byte) bool {
		detected := http.DetectContentType(data)
		return detected == "image/jpeg" || detected == "image/png"
	}
	switch mediaType {
	case "image/jpeg", "image/png":
		if isImage(body) {
			return 1
		}
	case "multipart/form-data":
		reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		var pages float64
		for {
			part, err := reader.NextPart()
			if err == io.EOF {
				return pages
			}
			if err != nil {
				return 0
			}
			if part.FileName() == "" {
				continue
			}
			var header [512]byte
			n, _ := io.ReadFull(part, header[:])
			if !isImage(header[:n]) {
				return 0
			}
			pages++
		}
	}
	return 0
}

func domesticToolInputTexts(contentType string, body []byte, query url.Values, fields ...string) []string {
	mediaType, params, _ := mime.ParseMediaType(contentType)
	var texts []string
	seen := make(map[string]struct{})
	addText := func(value string) {
		if _, exists := seen[value]; !exists && utf8.ValidString(value) {
			seen[value] = struct{}{}
			texts = append(texts, value)
		}
	}
	addValues := func(values url.Values) {
		for _, field := range fields {
			for _, value := range values[field] {
				addText(value)
			}
		}
	}
	switch mediaType {
	case "application/x-www-form-urlencoded":
		values, _ := url.ParseQuery(string(body))
		addValues(values)
	case "multipart/form-data":
		if params["boundary"] != "" {
			reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
			for {
				part, err := reader.NextPart()
				if err != nil {
					break
				}
				if part.FileName() == "" && slices.Contains(fields, part.FormName()) {
					if data, err := io.ReadAll(part); err == nil {
						addText(string(data))
					}
				}
				_ = part.Close()
			}
		}
	case "text/plain":
		if len(body) > 0 {
			addText(string(body))
		}
	default:
		if gjson.ValidBytes(body) {
			gjson.ParseBytes(body).ForEach(func(key, value gjson.Result) bool {
				field := strings.ToLower(key.String())
				if !slices.Contains(fields, field) {
					return true
				}
				if value.Type == gjson.String {
					addText(value.String())
				} else if field == "queries" && value.IsArray() {
					value.ForEach(func(_, item gjson.Result) bool {
						if item.Type == gjson.String {
							addText(item.String())
						}
						return true
					})
				}
				return true
			})
		}
	}
	addValues(query)
	return texts
}

func domesticToolBilledQuantity(tool domain.DomesticTool, header http.Header, body []byte, requestQuantity float64) (float64, bool) {
	var headerName string
	var paths []string
	switch tool {
	case domain.DomesticToolSearch, domain.DomesticToolFetch:
		return 1, true
	case domain.DomesticToolOCR:
		headerName = "X-Usage-Pages"
		paths = []string{"usage.pages", "usage.page_count", "page_count"}
	case domain.DomesticToolASR:
		headerName = "X-Usage-Duration-Seconds"
		paths = []string{"usage.duration_seconds", "usage.seconds", "duration_seconds"}
	case domain.DomesticToolTTS:
		headerName = "X-Usage-Billable-Characters"
		paths = []string{"usage.billable_characters", "usage.characters", "billable_characters", "extra_info.usage_characters"}
	default:
		return 0, false
	}
	parse := func(raw string) (float64, bool) {
		value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
		if err != nil || value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, false
		}
		if tool != domain.DomesticToolASR && value != math.Trunc(value) {
			return 0, false
		}
		return value, true
	}
	if value, ok := parse(header.Get(headerName)); ok {
		return value, true
	}
	if gjson.ValidBytes(body) {
		for _, path := range paths {
			if value, ok := parse(gjson.GetBytes(body, path).String()); ok {
				return value, true
			}
		}
		if tool == domain.DomesticToolOCR {
			if pages := gjson.GetBytes(body, "pages"); pages.IsArray() {
				return float64(pages.Get("#").Int()), true
			}
		}
	}
	return requestQuantity, requestQuantity > 0
}

// domesticToolWAVDuration measures PCM and IEEE-float WAV duration from sample
// frames. It also works after extra RIFF chunks such as LIST.
func domesticToolWAVDuration(reader io.Reader) float64 {
	var header [12]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil || string(header[:4]) != "RIFF" || string(header[8:]) != "WAVE" {
		return 0
	}
	size := int64(binary.LittleEndian.Uint32(header[4:8]))
	if size < 4 {
		return 0
	}
	riff := &io.LimitedReader{R: reader, N: size - 4}
	var sampleRate, frameBytes, audioBytes uint64
	var chunk [8]byte
	for riff.N > 0 {
		if _, err := io.ReadFull(riff, chunk[:]); err != nil {
			return 0
		}
		chunkSize := int64(binary.LittleEndian.Uint32(chunk[4:8]))
		remaining := chunkSize + chunkSize%2
		if remaining > riff.N {
			return 0
		}
		switch string(chunk[:4]) {
		case "fmt ":
			var formatBytes [16]byte
			if chunkSize < int64(len(formatBytes)) || sampleRate != 0 {
				return 0
			}
			if _, err := io.ReadFull(riff, formatBytes[:]); err != nil {
				return 0
			}
			format := binary.LittleEndian.Uint16(formatBytes[:2])
			if format != 1 && format != 3 {
				return 0
			}
			sampleRate = uint64(binary.LittleEndian.Uint32(formatBytes[4:8]))
			frameBytes = uint64(binary.LittleEndian.Uint16(formatBytes[12:14]))
			channels := uint64(binary.LittleEndian.Uint16(formatBytes[2:4]))
			bits := uint64(binary.LittleEndian.Uint16(formatBytes[14:16]))
			if frameBytes != channels*((bits+7)/8) || uint64(binary.LittleEndian.Uint32(formatBytes[8:12])) != sampleRate*frameBytes {
				return 0
			}
			remaining -= int64(len(formatBytes))
		case "data":
			audioBytes += uint64(chunkSize)
		}
		if _, err := io.CopyN(io.Discard, riff, remaining); err != nil {
			return 0
		}
	}
	if sampleRate == 0 || frameBytes == 0 || audioBytes%frameBytes != 0 {
		return 0
	}
	return float64(audioBytes/frameBytes) / float64(sampleRate)
}
