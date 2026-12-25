// Command ics runs the ICS message stream: one HTTP server, files on disk, and
// one web page. Everything smart is a client of it and lives elsewhere.
package main

import (
	"log"

	"ics/bus"
)

func main() {
	// Stored times are UTC, whatever the clock of the machine says.
	log.SetFlags(log.LstdFlags | log.LUTC | log.Lmsgprefix)
	log.SetPrefix("UTC ")

	if err := bus.Run(bus.LoadConfig()); err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}
