<p align="center">
  <img src="docs/logo.svg" alt="" width="64">
</p>
<h1 align="center">llm-status</h1>
<p align="center">A small menu bar helper that shows what your local LLMs and coding agents are busy with.</p>
<p align="center">
  <img src="docs/menu-bar.png" alt="Two Claude Code sessions in the menu bar, page 1 of 2" width="155">
  <br>
  <img src="docs/menu.png" alt="The llm-status menu with speed graph and three Claude Code sessions" width="272">
</p>

- Each working model in the menu bar: prompt processing with progress (`PP 41% 31K/77K`) or generation with its speed (`GEN 2.5K 65t/s`); a coding agent session under its project with the time of its turn (`GEN 42s`), and for 10 seconds after the turn its duration and speed (`GEN 1m 92t/s`). With more than two, the columns page every 4 seconds (`1/2`)
- Graphs of generation and prompt processing speed over the last two minutes
- Local LLMs ([oMLX](https://github.com/jundot/omlx), [Ollama](https://ollama.com)): loaded models, their memory, live requests, cache efficiency and token totals; with oMLX also how full the context is while a request runs (`ctx 9.4K/33K`)
- [Claude Code](https://claude.com/claude-code) sessions with their tokens per second and context size, [Codex](https://github.com/openai/codex) sessions with their tokens per second, [Kiro](https://kiro.dev) sessions with their credits, shown until quiet for 10 minutes

The menu bar shows `LLM/off` while no server runs, `LLM/idle` while models are loaded but not working, and `LLM/busy` while oMLX works on a request it lists no details for yet.

Tip: click a label in a graph, like `Gen 65 t/s`, to hide that line.

For CPU, RAM, GPU, network, disk and battery, see [mac-status](https://github.com/toniarndt/mac-status).

## Install

Needs a Mac with Apple Silicon and [Homebrew](https://brew.sh).

```sh
brew install toniarndt/tap/llm-status
brew services start llm-status
```

`brew services` starts llm-status at login and restarts it after a crash. Update with `brew upgrade llm-status`; the running llm-status then restarts itself with the new version.

## Uninstall

```sh
brew services stop llm-status; brew uninstall llm-status
```

## Troubleshooting

Errors are written to `$(brew --prefix)/var/log/llm-status.log`. To restart llm-status:

```sh
brew services restart llm-status
```

## License

llm-status is free and open source under the [MIT License](LICENSE). You can use, change and share it, also commercially, as long as you keep the copyright notice.
