// Package strictjson decodes Kea's bounded operator and client inputs.
// This policy is intentionally separate from third-party provider formats.
package strictjson

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
)

// Decode rejects explicit null at every depth. Otherwise a null model,
// source, index or observed amount could be mistaken for an omitted field.
// JSON v2 also rejects duplicate names, trailing data and invalid UTF-8.
func Decode(data []byte, v any) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(data))
	for {
		token, err := dec.ReadToken()
		if err == io.EOF {
			break
		}
		if err != nil || token.Kind() == 'n' {
			return false
		}
	}
	return json.Unmarshal(data, v, json.RejectUnknownMembers(true)) == nil
}
