// Command llm-status shows what local LLMs (oMLX, Ollama), Claude Code, Codex and Kiro are
// doing in the macOS menu bar, with speed graphs and model details in its menu.
package main

import "github.com/toniarndt/llm-status/internal/menubar"

// version is set at build time (-ldflags "-X main.version=…"); other builds show "dev".
var version = "dev"

func main() {
	go exitWhenReplaced()
	menubar.Run(version)
}
