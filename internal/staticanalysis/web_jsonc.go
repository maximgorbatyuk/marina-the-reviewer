package staticanalysis

import (
	"encoding/json"
	"io"
	"strings"
)

func webJSONC(input string) string {
	var output strings.Builder
	inString, escape := false, false
	pendingComma := false
	var previous byte
	for i := 0; i < len(input); i++ {
		c := input[i]
		if inString {
			output.WriteByte(c)
			if c == '"' && !escape {
				inString = false
				previous = c
			}
			escape = c == '\\' && !escape
			continue
		}
		if c == '/' && i+1 < len(input) {
			switch input[i+1] {
			case '/':
				n := strings.IndexByte(input[i+2:], '\n')
				if n < 0 {
					return output.String()
				}
				i += n + 2
				output.WriteByte('\n')
				continue
			case '*':
				n := strings.Index(input[i+2:], "*/")
				if n < 0 {
					return ""
				}
				i += n + 3
				output.WriteByte(' ')
				continue
			}
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			output.WriteByte(c)
			continue
		}
		if pendingComma {
			if c != '}' && c != ']' {
				output.WriteByte(',')
			}
			pendingComma = false
		}
		if c == ',' {
			if previous == '[' || previous == '{' || previous == ':' || previous == ',' || previous == 0 {
				return ""
			}
			pendingComma = true
			previous = c
			continue
		}
		inString = c == '"'
		previous = c
		output.WriteByte(c)
	}
	if pendingComma {
		return ""
	}
	return output.String()
}

func webUniqueJSONObject(content string) bool {
	decoder := json.NewDecoder(strings.NewReader(content))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') || !webJSONValue(decoder, first, 0) {
		return false
	}
	_, err = decoder.Token()
	return err == io.EOF
}

func webJSONValue(decoder *json.Decoder, token json.Token, depth int) bool {
	if depth > 64 {
		return false
	}
	object := token == json.Delim('{')
	if !object && token != json.Delim('[') {
		return true
	}
	var keys map[string]bool
	if object {
		keys = map[string]bool{}
	}
	for decoder.More() {
		if object {
			key, err := decoder.Token()
			name, ok := key.(string)
			if err != nil || !ok || keys[name] {
				return false
			}
			keys[name] = true
		}
		next, err := decoder.Token()
		if err != nil || !webJSONValue(decoder, next, depth+1) {
			return false
		}
	}
	_, err := decoder.Token()
	return err == nil
}
