package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"

	"github.com/totoland/sqlmcp/internal/httpserver"
	"github.com/totoland/sqlmcp/internal/mcpserver"
	"github.com/totoland/sqlmcp/internal/store"
)

//go:embed web/*
var webFS embed.FS

func main() {
	addr := flag.String("addr", "0.0.0.0:3847", "HTTP listen address")
	dataDir := flag.String("data", defaultDataDir(), "data directory")
	mcpMode := flag.Bool("mcp", false, "run as MCP stdio server")
	mcpHTTP := flag.String("mcp-http", "", "run only the MCP server over Streamable HTTP on this address (e.g. 127.0.0.1:3848)")
	flag.Parse()

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		log.Fatal(err)
	}
	st, err := store.Open(filepath.Join(*dataDir, "app.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer st.Close()

	if *mcpHTTP != "" {
		fmt.Printf("sqlmcp MCP (Streamable HTTP)  http://%s%s\n", *mcpHTTP, mcpserver.HTTPEndpoint)
		log.Fatal(mcpserver.ServeStreamableHTTP(st, *mcpHTTP))
	}

	if *mcpMode || (len(flag.Args()) > 0 && flag.Args()[0] == "mcp") {
		if err := mcpserver.ServeStdio(st); err != nil {
			log.Fatal(err)
		}
		return
	}

	web, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatal(err)
	}
	srv := httpserver.New(st, web)
	srv.DataDir = *dataDir
	srv.DefaultDataDir = defaultDataDir()
	fmt.Printf("sqlmcp UI  http://%s\n", *addr)
	fmt.Printf("MCP stdio  sqlmcp --mcp\n")
	fmt.Printf("MCP http   http://%s%s\n", *addr, mcpserver.HTTPEndpoint)
	log.Fatal(http.ListenAndServe(*addr, srv.Handler()))
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "./data"
	}
	return filepath.Join(home, ".sqlmcp")
}
