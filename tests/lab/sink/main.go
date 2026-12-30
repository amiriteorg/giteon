// Command sink stands in for the service that receives alerts. It prints what it gets, one line per call, and
// refuses calls to /gone.
package main

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"os"
)

func main() {
	out := json.NewEncoder(os.Stdout)
	log.Fatal(http.ListenAndServe(":9000", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err == nil {
			err = out.Encode(map[string]any{"path": r.URL.Path, "authorization": r.Header.Get("Authorization"), "body": json.RawMessage(body)})
		}
		if err != nil {
			log.Print(err)
		}
	})))
}
