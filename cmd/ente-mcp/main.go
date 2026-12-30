// ente-mcp: a read-only MCP server for a self-hosted Ente Photos library.
//
//	ente-mcp login   interactive login; writes the secrets file (mode 600)
//	ente-mcp         serve MCP over stdio
//
// Never logs credentials, keys, tokens or decrypted metadata.
package main

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/anandhakrishnanaji/ente-mcp/internal/clip"
	"github.com/anandhakrishnanaji/ente-mcp/internal/ente"
	"github.com/anandhakrishnanaji/ente-mcp/internal/index"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"
)

var version = "dev" // set by -ldflags "-X main.version=…" in releases

func main() {
	log.SetOutput(os.Stderr) // stdout carries MCP frames
	log.SetPrefix("ente-mcp: ")
	var err error
	switch arg := strings.Join(os.Args[1:], " "); arg {
	case "login":
		err = login()
	case "", "serve":
		err = serve()
	default:
		err = fmt.Errorf("unknown command %q (use: login | serve)", arg)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func secretsPath() string {
	if p := os.Getenv("ENTE_MCP_SECRETS"); p != "" {
		return p
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "ente-mcp", "secrets.json")
}

func login() error {
	api := os.Getenv("ENTE_API") // empty = hosted Ente (api.ente.com)
	in := bufio.NewReader(os.Stdin)
	readLine := func(prompt string) (string, error) {
		fmt.Fprint(os.Stderr, prompt)
		s, err := in.ReadString('\n')
		return strings.TrimSpace(s), err
	}
	email := os.Getenv("ENTE_EMAIL")
	if email == "" {
		var err error
		if email, err = readLine("Email: "); err != nil {
			return err
		}
	}
	c := ente.New(api)
	fmt.Fprintln(os.Stderr, "Server:", c.API())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	sess, err := c.Login(ctx, email, ente.Prompts{
		Password: func() (string, error) {
			if p := os.Getenv("ENTE_PASSWORD"); p != "" {
				return p, nil
			}
			fmt.Fprint(os.Stderr, "Password: ")
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			return string(b), err
		},
		Code: func(label string) (string, error) { return readLine(label + ": ") },
		Wait: func(msg string) error { fmt.Fprintln(os.Stderr, msg); _, err := readLine(""); return err },
	})
	if err != nil {
		return fmt.Errorf("login: %w", err)
	}
	path := secretsPath()
	if err := c.SaveSecrets(path, sess); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Logged in (user id %d). Secrets saved to %s (mode 600).\n", sess.UserID, path)
	return nil
}

func serve() error {
	c, sess, err := ente.LoadSecrets(secretsPath())
	if err != nil {
		return err
	}
	idx := index.New(c, sess)
	idx.Access = index.Access{
		Only:          splitList(os.Getenv("ENTE_MCP_ALBUMS")),
		Exclude:       splitList(os.Getenv("ENTE_MCP_EXCLUDE_ALBUMS")),
		IncludeHidden: os.Getenv("ENTE_MCP_INCLUDE_HIDDEN") == "1",
	}
	ctx := context.Background()
	go func() { // first full sync in the background so the MCP handshake isn't blocked
		start := time.Now()
		if err := idx.Refresh(ctx, true); err != nil {
			log.Printf("initial sync failed (will retry on next tool call): %v", err)
			return
		}
		log.Printf("initial sync done in %s", time.Since(start).Round(time.Millisecond))
	}()
	s := mcp.NewServer(&mcp.Implementation{Name: "ente-mcp", Version: version}, nil)
	var embed func(string) ([]float32, error)
	if dir := os.Getenv("ENTE_MCP_CLIP_DIR"); dir != "" {
		load := sync.OnceValues(func() (*clip.Encoder, error) { return clip.Load(dir) }) // ~70 MB, so only when first used
		embed = func(text string) ([]float32, error) {
			e, err := load()
			if err != nil {
				return nil, err
			}
			return e.Embed(text), nil
		}
	}
	addTools(s, c, idx, embed)
	return s.Run(ctx, &mcp.StdioTransport{})
}

// splitList parses "a, b,c" into trimmed non-empty entries.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
