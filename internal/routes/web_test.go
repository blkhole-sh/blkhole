package routes

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/blkhole-sh/blkhole/internal/controllers"
	"github.com/go-chi/chi/v5"
)

func TestInitWebDoesNotExposeLocalStaticDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("static", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("static/local.txt", []byte("local contents"), 0o600); err != nil {
		t.Fatal(err)
	}

	controller := controllers.NewWebController(nil, nil, controllers.NewQuoteController(), controllers.WebControllerConfig{})
	router := chi.NewRouter()
	InitWeb(router, controller, nil)

	for _, path := range []string{"/static/", "/static/local.txt", "/assets/local.txt"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if strings.Contains(w.Body.String(), "local contents") {
			t.Fatalf("%s leaked local filesystem file", path)
		}
		if w.Code != http.StatusNotFound {
			t.Errorf("%s: got status %d, want 404", path, w.Code)
		}
	}
}
