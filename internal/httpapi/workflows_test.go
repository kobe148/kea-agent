package httpapi_test

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

func TestWorkflowControlAndArtifact(t *testing.T) {
	site := newSite(t)
	const root = "/v1/workflows"
	const task = `{"name":"inspect","input":{"skill":"reconcile","ref":"order-42","question":"do-not-export","window":"2026-06-01","reported":400}}`
	body := `{"tasks":[` + task + `]}`
	check(t, site.do(t, root, strings.Replace(body, "inspect", "../unsafe", 1), ""), 400)
	check(t, site.do(t, root, strings.Replace(body, "order-42", "foreign", 1), ""), 403)
	check(t, site.do(t, root, strings.Replace(body, `"name"`, `"command":"shell","name"`, 1), ""), 400)
	created := site.do(t, root, body, "")
	path := created.Header.Get("Location")
	check(t, created, 201)
	if !strings.HasPrefix(path, root+"/") || !strings.Contains(check(t, site.do(t, root, "", ""), 200), strings.TrimPrefix(path, root+"/")) {
		t.Fatal(path)
	}
	check(t, site.do(t, root, body, ""), 200)
	check(t, site.do(t, path+"/artifact", "", ""), 409)
	check(t, site.do(t, path+"/pause", `{"revision":1}`, ""), 200)
	check(t, site.do(t, path+"/resume", `{"revision":1}`, ""), 409)
	check(t, site.do(t, path+"/resume", `{"revision":2}`, ""), 200)
	for {
		ok, err := site.s.WorkOne(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			break
		}
	}
	response := site.do(t, path+"/artifact", "", "")
	raw := check(t, response, 200)
	if response.Header.Get("Content-Type") != "application/json" || response.Header.Get("Content-Disposition") != `attachment; filename="kea-workflow.json"` || response.Header.Get("X-Content-Type-Options") != "nosniff" || !strings.Contains(raw, "page_api_gap") || strings.Contains(raw, "order-42") || strings.Contains(raw, "do-not-export") ||
		response.Header.Get("ETag") != fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(raw))) ||
		raw != check(t, site.do(t, path+"/artifact", "", ""), 200) {
		t.Fatal(raw)
	}
	check(t, site.do(t, path+"/cancel", `{"revision":3}`, ""), 409)
}
