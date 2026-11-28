package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/mhsanaei/3x-ui/v3/internal/database"
	"github.com/mhsanaei/3x-ui/v3/internal/database/dbtest"
	"github.com/mhsanaei/3x-ui/v3/internal/database/model"
)

func TestOutboundPoolCRUDRejectsUnusableMembersAndPreservesStableTag(t *testing.T) {
	dbtest.InitDB(t, filepath.Join(t.TempDir(), "x-ui.db"))
	tpl := `{"outbounds":[{"tag":"forward","protocol":"socks","settings":{"servers":[{"address":"192.0.2.1","port":1080}]}},{"tag":"direct","protocol":"freedom"}]}`
	row := model.Setting{Key: "xrayTemplateConfig"}
	if err := database.GetDB().Where(&row).Assign(model.Setting{Value: tpl}).FirstOrCreate(&row).Error; err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	router := gin.New()
	NewXraySettingController(router.Group("/panel/api"))
	poolsURL := "/panel/api/xray/outbound-pools"
	type envelope struct {
		Success bool            `json:"success"`
		Msg     string          `json:"msg"`
		Obj     json.RawMessage `json:"obj"`
	}
	call := func(method, path, body string, success bool) envelope {
		t.Helper()
		req := httptest.NewRequest(method, poolsURL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var response envelope
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Success != success {
			t.Fatalf("%s %s = HTTP %d %s, want success=%t", method, path, w.Code, w.Body.String(), success)
		}
		return response
	}
	call(http.MethodPost, "", `{"name":"invalid","members":["direct"]}`, false)
	created := call(http.MethodPost, "", `{"name":"Manual","members":["forward","forward"]}`, true)
	var saved struct {
		ID      int      `json:"id"`
		Tag     string   `json:"tag"`
		Members []string `json:"members"`
	}
	if err := json.Unmarshal(created.Obj, &saved); err != nil || saved.ID != 1 || saved.Tag != "xui-pool-1" || len(saved.Members) != 1 || saved.Members[0] != "forward" {
		t.Fatalf("created pool = %s", created.Obj)
	}
	call(http.MethodPost, "/1", `{"name":"Changed","members":["missing"]}`, false)
	call(http.MethodPost, "/1", `{"name":"Renamed","members":["forward"]}`, true)
	state := call(http.MethodGet, "", "", true)
	var listed struct {
		Pools []struct{ Name, Tag string }
	}
	if err := json.Unmarshal(state.Obj, &listed); err != nil || len(listed.Pools) != 1 || listed.Pools[0].Tag != saved.Tag || listed.Pools[0].Name != "Renamed" {
		t.Fatalf("listed pools = %s", state.Obj)
	}
	call(http.MethodDelete, "/1", "", true)
	call(http.MethodDelete, "/1", "", false)
}
