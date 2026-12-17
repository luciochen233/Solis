// Command fakeservice runs the fake label service on its own, for trying
// Solis's print dialog without a printer:
//
//	go run ./internal/labelprint/fakeservice/cmd -key <43-character key>
//
// It prints nothing anywhere; "printing" is a job that ends as -final says.
package main

import (
	"flag"
	"log"
	"net/http"

	"Solis/internal/labelprint"
	"Solis/internal/labelprint/fakeservice"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8768", "address to listen on")
	app := flag.String("app", "solis", "app id to accept")
	key := flag.String("key", "", "the app's pre-shared key (43 characters of base64url)")
	offline := flag.Bool("offline", false, "report the printer as offline")
	final := flag.String("final", labelprint.JobDone, "how jobs end: done, unconfirmed or failed")
	styles := flag.Int("styles", 1, "number of styles to offer (1 or 2)")
	flag.Parse()

	if _, err := labelprint.ParseKey(*key); err != nil {
		log.Fatalf("-key: %v", err)
	}
	service := fakeservice.New(*app, *key)
	service.SetOnline(!*offline)
	service.SetFinalStatus(*final)
	if *styles > 1 {
		service.SetStyles([]labelprint.Style{
			{ID: "1", Name: "Standard", Default: true, EntriesPerPage: 2},
			{ID: "shelf", Name: "Shelf, whole strip", EntriesPerPage: 1},
		})
	}
	log.Printf("fake label service for app %q on http://%s", *app, *listen)
	log.Fatal(http.ListenAndServe(*listen, service))
}
