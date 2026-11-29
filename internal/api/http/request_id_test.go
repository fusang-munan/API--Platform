package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/starprince1234/Nebula-api/internal/usage"
)

func TestRequestContextReturnsOneQueryableRequestID(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use((&Server{}).requestContext())
	router.GET("/", func(c *gin.Context) {
		respond(c, http.StatusOK, gin.H{"request_id": requestID(c)})
	})
	for _, values := range [][]string{{"student-call_12.a"}, {"."}, {"a/b"}, {"a\x00b"}, {" leading"}, {"same", "same"}} {
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, value := range values {
			request.Header.Add("X-Request-ID", value)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		var body struct {
			Data struct {
				RequestID string `json:"request_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		id := response.Header().Get("X-Request-ID")
		if response.Code != http.StatusOK || !usage.IsSafeRequestID(id) || body.Data.RequestID != id || len(response.Header().Values("X-Request-ID")) != 1 {
			t.Fatalf("request/response ID mismatch for %q: status=%d id=%q body=%+v headers=%v", values, response.Code, id, body, response.Header())
		}
		if len(values) == 1 && values[0] == "student-call_12.a" && id != values[0] {
			t.Fatalf("safe client ID changed: got %q", id)
		}
	}
}
