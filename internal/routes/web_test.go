package routes

import (
	"embed"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"testing/fstest"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/go-chi/chi/v5"
)

func TestInitWebDoesNotExposeLocalStaticDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("static", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("static/local.txt", []byte("local contents"), 0600); err != nil {
		t.Fatal(err)
	}
	index := "<html>app</html>"
	controller := controllers.NewWebController(fstest.MapFS{"index.html": {Data: []byte(index)}}, "")
	router := chi.NewRouter()
	InitWeb(router, controller, &embed.FS{}, "false")
	for _, path := range []string{"/static/", "/static/local.txt"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Body.String() != index {
			t.Errorf("%s: expected embedded SPA fallback, got %q", path, w.Body.String())
		}
	}
}
