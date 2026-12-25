// Command ics is the ICS-Core binary: it runs the Message Bus HTTP server
// and the AI Pipeline consumer together in a single process.
package main

import (
	"fmt"
	"log"

	"ics/bus"
	"ics/pipeline"
)

func main() {
	// Stored times are UTC, whatever the clock of the machine says.
	log.SetFlags(log.LstdFlags | log.LUTC | log.Lmsgprefix)
	log.SetPrefix("UTC ")

	cfg := bus.LoadConfig()

	// Pipeline is a passive SSE consumer; it authenticates to the bus with the
	// same token and runs alongside the server, consuming the local bus
	// (override with ICS_BUS_URL to consume a remote instance).
	go pipeline.Start(fmt.Sprintf("http://127.0.0.1:%d", cfg.Port), cfg.Token)

	if err := bus.Run(cfg); err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}
