// Command fake-unifi serves the in-memory UniFi Network API used by the
// operator's tests. It is for end-to-end tests and local development only.
//
//	FAKE_UNIFI_API_KEY=dev go run ./cmd/fake-unifi --listen :8080
//	FAKE_UNIFI_USERNAME=admin FAKE_UNIFI_PASSWORD=pw go run ./cmd/fake-unifi
package main

import (
	"errors"
	"flag"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/imaustink/unifi-operator/internal/unifi/fake"
)

func main() {
	listen := flag.String("listen", ":8080", "address to listen on")
	hideSecrets := flag.Bool("hide-secrets", false, "strip x_* fields from responses")
	flag.Parse()

	key := os.Getenv("FAKE_UNIFI_API_KEY")
	user, pass := os.Getenv("FAKE_UNIFI_USERNAME"), os.Getenv("FAKE_UNIFI_PASSWORD")
	if key == "" && (user == "" || pass == "") {
		log.Fatal("set FAKE_UNIFI_API_KEY and/or FAKE_UNIFI_USERNAME and FAKE_UNIFI_PASSWORD")
	}
	s := fake.New(key)
	s.Username, s.Password = user, pass
	s.HideSecrets = *hideSecrets

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("/", s)

	srv := &http.Server{Addr: *listen, Handler: logRequests(mux), ReadHeaderTimeout: 10 * time.Second}
	log.Printf("fake UniFi Network API listening on %s", *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			log.Printf("%s %s", r.Method, r.URL.Path)
		}
		next.ServeHTTP(w, r)
	})
}
