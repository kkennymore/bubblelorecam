// Command chisel-server runs the public Chisel server that BubbleloreCam
// connects to for remote streaming. It is compiled from the same Chisel source
// as the app (compiled in), so there is no separate third-party installation:
// copy this single binary to any public machine (a VPS), open the configured
// TCP ports in its firewall, and BubbleloreCam's "Stream remotely" setting
// will connect to it.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/jpillora/chisel/server"
)

func main() {
	port := flag.Int("port", 8765, "port to listen on for client connections")
	token := flag.String("token", "", "shared secret, must match the app's Remote password (required)")
	reverse := flag.Bool("reverse", true, "allow reverse (client-initiated) tunnels")
	keySeed := flag.String("keyseed", "bubblelorecam-chisel-server", "SSH host-key seed; keep the default so the fingerprint stays stable")
	flag.Parse()

	if *token == "" {
		fmt.Fprintln(os.Stderr, "chisel-server: -token is required (use the same password you enter in the app's Stream remotely settings)")
		os.Exit(1)
	}

	s, err := chserver.NewServer(&chserver.Config{
		Auth:    "bubblelorecam:" + *token,
		Reverse: *reverse,
		KeySeed: *keySeed,
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "chisel-server:", err)
		os.Exit(1)
	}

	fmt.Printf("chisel-server listening on :%d (reverse=%v)\n", *port, *reverse)
	if err := s.Run("0.0.0.0", fmt.Sprintf("%d", *port)); err != nil {
		fmt.Fprintln(os.Stderr, "chisel-server:", err)
		os.Exit(1)
	}
}
