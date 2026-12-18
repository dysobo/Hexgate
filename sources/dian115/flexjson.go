package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// flexInt decodes JSON integers, floats, numeric strings, empty strings, or null.
type flexInt int

func (f *flexInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = flexInt(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(trimmed, &fl); err == nil {
		*f = flexInt(int(fl))
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		if iv, err := strconv.Atoi(s); err == nil {
			*f = flexInt(iv)
			return nil
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil {
			*f = flexInt(int(fv))
			return nil
		}
		*f = 0
		return nil
	}
	*f = 0
	return nil
}

// flexInt64 decodes JSON int64, floats, numeric strings, empty strings, or null.
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = flexInt64(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(trimmed, &fl); err == nil {
		*f = flexInt64(int64(fl))
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			*f = flexInt64(iv)
			return nil
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil {
			*f = flexInt64(int64(fv))
			return nil
		}
		*f = 0
		return nil
	}
	*f = 0
	return nil
}

// flexBool decodes JSON booleans, 0/1 numbers, or "true"/"false"/"1"/"0" strings.
type flexBool bool

func (f *flexBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = false
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		*f = flexBool(b)
		return nil
	}
	var n int
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = flexBool(n != 0)
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "1", "true", "yes", "on":
			*f = true
		default:
			*f = false
		}
		return nil
	}
	*f = false
	return nil
}

// flexString decodes JSON strings, numbers, booleans, or null into a string.
type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = flexString(n.String())
		return nil
	}
	var b bool
	if err := json.Unmarshal(trimmed, &b); err == nil {
		if b {
			*f = "true"
		} else {
			*f = ""
		}
		return nil
	}
	*f = ""
	return nil
}

// flexIntSlice decodes JSON []int, []string, CSV string, or single integer.
type flexIntSlice []int

func (f *flexIntSlice) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	var arr []flexInt
	if err := json.Unmarshal(trimmed, &arr); err == nil {
		out := make([]int, 0, len(arr))
		for _, v := range arr {
			out = append(out, int(v))
		}
		*f = out
		return nil
	}
	var single int
	if err := json.Unmarshal(trimmed, &single); err == nil {
		*f = []int{single}
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			*f = nil
			return nil
		}
		if strings.HasPrefix(s, "[") {
			var nested []flexInt
			if err := json.Unmarshal([]byte(s), &nested); err == nil {
				out := make([]int, 0, len(nested))
				for _, v := range nested {
					out = append(out, int(v))
				}
				*f = out
				return nil
			}
		}
		parts := strings.FieldsFunc(s, func(r rune) bool {
			return r == ',' || r == ';' || r == ' ' || r == '/'
		})
		out := make([]int, 0, len(parts))
		for _, p := range parts {
			if iv, err := strconv.Atoi(strings.TrimSpace(p)); err == nil {
				out = append(out, iv)
			}
		}
		*f = out
		return nil
	}
	*f = nil
	return nil
}

// flexFileList decodes file_list as []string, []object (extracting name/file_name/path/title),
// JSON-encoded string, or newline-delimited string.
type flexFileList []string

func (f *flexFileList) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = nil
		return nil
	}
	if trimmed[0] == '[' {
		var rawItems []json.RawMessage
		if err := json.Unmarshal(trimmed, &rawItems); err != nil {
			*f = nil
			return nil
		}
		out := make([]string, 0, len(rawItems))
		for _, elem := range rawItems {
			e := bytes.TrimSpace(elem)
			if len(e) == 0 || bytes.Equal(e, []byte("null")) {
				continue
			}
			var s string
			if err := json.Unmarshal(e, &s); err == nil {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
				continue
			}
			var obj struct {
				Name     flexString `json:"name"`
				FileName flexString `json:"file_name"`
				Filename flexString `json:"filename"`
				Path     flexString `json:"path"`
				Title    flexString `json:"title"`
			}
			if err := json.Unmarshal(e, &obj); err == nil {
				name := firstNonEmpty(string(obj.Name), string(obj.FileName), string(obj.Filename), string(obj.Path), string(obj.Title))
				if name != "" {
					out = append(out, name)
				}
			}
		}
		*f = out
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			*f = nil
			return nil
		}
		if strings.HasPrefix(s, "[") {
			var nested flexFileList
			if err := json.Unmarshal([]byte(s), &nested); err == nil {
				*f = nested
				return nil
			}
		}
		var out []string
		for _, line := range strings.Split(s, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				out = append(out, line)
			}
		}
		*f = out
		return nil
	}
	*f = nil
	return nil
}

// UnmarshalJSON for portalTagDecoded tolerates null, empty string, empty array,
// JSON-encoded string, or object with mixed value types.
func (t *portalTagDecoded) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("[]")) || bytes.Equal(trimmed, []byte(`""`)) {
		*t = portalTagDecoded{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			s = strings.TrimSpace(s)
			if strings.HasPrefix(s, "{") {
				return t.UnmarshalJSON([]byte(s))
			}
		}
		*t = portalTagDecoded{}
		return nil
	}
	if trimmed[0] != '{' {
		*t = portalTagDecoded{}
		return nil
	}
	var raw struct {
		Resolution flexString `json:"resolution"`
		Source     flexString `json:"source"`
		VideoCodec flexString `json:"video_codec"`
		AudioCodec flexString `json:"audio_codec"`
		HDR        flexString `json:"hdr"`
		FrameRate  flexString `json:"frame_rate"`
		ChnSub     flexString `json:"chn_sub"`
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		*t = portalTagDecoded{}
		return nil
	}
	*t = portalTagDecoded{
		Resolution: strings.TrimSpace(string(raw.Resolution)),
		Source:     strings.TrimSpace(string(raw.Source)),
		VideoCodec: strings.TrimSpace(string(raw.VideoCodec)),
		AudioCodec: strings.TrimSpace(string(raw.AudioCodec)),
		HDR:        strings.TrimSpace(string(raw.HDR)),
		FrameRate:  strings.TrimSpace(string(raw.FrameRate)),
		ChnSub:     strings.TrimSpace(string(raw.ChnSub)),
	}
	return nil
}

func truncateBodySnippet(body []byte, maxLen int) string {
	s := strings.TrimSpace(string(body))
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if maxLen > 0 && len(s) > maxLen {
		return fmt.Sprintf("%s...", s[:maxLen])
	}
	return s
}
