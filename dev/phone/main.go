// phone bonds an SRT stream over several simulated links. It lets you test
// SRTLA ingest with ffmpeg instead of a real phone.
package main

import (
	"flag"
	"io"
	"log"
	"net"
	"time"

	"github.com/TheGalitube/Galitube-IRL-Toolkit/internal/srtla/srtlatest"
)

func main() {
	server := flag.String("server", "127.0.0.1:15000", "galirl's SRTLA port on this machine")
	listen := flag.String("listen", "127.0.0.1:6000", "ffmpeg sends SRT here")
	loss := flag.Float64("loss", 0, "packet loss in percent on link 1")
	fail := flag.Duration("fail", 0, "link 2 fails after this time (0 = never)")
	flag.Parse()
	addr, err := net.ResolveUDPAddr("udp", *server)
	if err != nil {
		log.Fatal(err)
	}
	s, err := srtlatest.Start(addr, 2)
	if err != nil {
		log.Fatal(err)
	}
	in, err := net.ListenPacket("udp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	out, err := net.Dial("udp", s.Addr())
	if err != nil {
		log.Fatal(err)
	}
	peer := make(chan net.Addr, 1)
	go func() {
		to := <-peer
		b := make([]byte, 1500)
		for {
			n, err := out.Read(b)
			if err != nil {
				log.Fatal(err)
			}
			_, _ = in.WriteTo(b[:n], to)
		}
	}()
	// Start losing packets only after the connection is up.
	time.AfterFunc(5*time.Second, func() { s.Links[0].Loss.Store(uint32(*loss * 10)) })
	if *fail > 0 {
		time.AfterFunc(*fail, func() { log.Print("link 2 fails"); s.Links[1].Down.Store(true) })
	}
	log.Printf("ready, send SRT to %s", *listen)
	b := make([]byte, 1500)
	for {
		n, from, err := in.ReadFrom(b)
		if err != nil {
			log.Fatal(err)
		}
		select {
		case peer <- from:
		default:
		}
		if _, err := out.Write(b[:n]); err == io.ErrClosedPipe {
			return
		}
	}
}
