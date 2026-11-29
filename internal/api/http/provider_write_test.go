package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestProviderWritesWithNewCredentialRequireHTTPS(t *testing.T) {
	server := &Server{}
	router := gin.New()
	router.POST("/providers", server.createProvider)
	router.PATCH("/providers/:provider_id", server.updateProvider)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, "/providers", `{"name":"Fixture","base_url":"https://fixture.example.test","credential":"fixture-one"}`},
		{http.MethodPost, "/providers", `{"name":"Fixture","base_url":"https://fixture.example.test","credentials":[{"label":"A","credential":"fixture-one"}]}`},
		{http.MethodPatch, "/providers/" + uuid.NewString(), `{"credentials":[{"label":"B","credential":"fixture-two"}]}`},
	} {
		request := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusBadRequest || response.Header().Get("Cache-Control") != "no-store" ||
			!strings.Contains(response.Body.String(), "可信 HTTPS") || strings.Contains(response.Body.String(), "fixture-") {
			t.Fatalf("credential was not rejected before reaching storage: status=%d cache=%q",
				response.Code, response.Header().Get("Cache-Control"))
		}
	}
}
