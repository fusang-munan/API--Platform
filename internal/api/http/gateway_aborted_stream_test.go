package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestGatewayStreamAbortSurvivesRecovery(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		engine := gin.New()
		engine.Use((&Server{}).recovery())
		engine.GET("/v1/responses", gin.WrapF(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: fixture\n\n")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}))
		server := httptest.NewUnstartedServer(engine)
		server.EnableHTTP2 = http2
		server.StartTLS()
		response, err := server.Client().Get(server.URL + "/v1/responses")
		if err != nil {
			server.Close()
			t.Fatal(err)
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		server.Close()
		if readErr == nil || string(body) != "data: fixture\n\n" || (response.ProtoMajor == 2) != http2 {
			t.Fatalf("HTTP/2=%t protocol=%s prefix=%q interruption=%v", http2, response.Proto, body, readErr)
		}
	}
}
