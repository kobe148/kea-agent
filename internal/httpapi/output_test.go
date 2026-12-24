package httpapi

import (
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReplyKeepsMarkupAsData(t *testing.T) {
	value := "<mark>example & detail</mark>\nnext line"
	w := httptest.NewRecorder()
	reply(w, 200, map[string]string{"message": value})
	raw := w.Body.Bytes()
	var result map[string]string
	if w.Header().Get("Content-Type") != "application/json" || strings.ContainsAny(string(raw), "<>&\n") || json.Unmarshal(raw, &result) != nil || result["message"] != value {
		t.Fatal("JSON representation changed the text or left markup unescaped")
	}
}
