# Changelog

## 1.5.1 (unreleased)

- Fix the memory check on AMD GPUs. The poller only ran `nvidia-smi`, so on AMD no GPU memory was known and every context size read `? unknown` ("GPU memory unknown"). GPU memory now comes from `nvidia-smi`, then `amd-smi --json`, then `rocm-smi --json`, then the amdgpu driver's files under `/sys/class/drm` (VRAM and GTT sizes, load, temperature, power). The stock container has no AMD tool, so it reads `/sys`, which needs no change to the compose files. First working source wins; the log says which.
- AMD memory counting: a discrete card counts VRAM only. An APU counts VRAM + GTT (the system memory it can address) and is labelled `shared` in the GPU panel and on the context screen. APUs are recognised by memory type (DDR, LPDDR) from amd-smi, else by a small VRAM carve-out beside a much larger GTT pool. `GPU_AMD_UNIFIED=auto|on|off` overrides this.
- The GPU panel shows AMD GPUs with name, VRAM used/total, load, temperature and power.
- Several AMD GPUs: Auto adds up their free memory and each gets a per-GPU target.
- A single-GPU target now sends `--device ROCm<n>` on AMD (it always sent `CUDA<n>`, which a ROCm runner does not know). `GPU_DEVICE_PREFIX` sets another name, such as `Vulkan` for a Vulkan runner.
- When no GPU memory source works, the context screen and the fit result say `no GPU memory source found` with what was tried, instead of unexplained unknowns.
- New settings: `AMD_SMI`, `ROCM_SMI` (tool paths), `GPU_AMD_UNIFIED`, `GPU_DEVICE_PREFIX`; YAML `gpu.amd_smi_path`, `gpu.rocm_smi_path`, `gpu.amd_unified`, `gpu.device_prefix`. The AMD compose files document them.

## 1.5.0 (2026-12-04)

- Add `docker-compose.amd.yml` for hosts with AMD GPUs. It matches `docker-compose.yml` except for the GPU device section (`/dev/kfd` and `/dev/dri`, plus the host `video` and `render` groups). Docker Model Runner still runs on the host; use `docker model install-runner --gpu rocm` (or `--gpu vulkan`). The GPU panel remains NVIDIA-only and shows `n/a` on AMD.
- `docker-compose.amd.yml` requires numeric `VIDEO_GID` and `RENDER_GID` in `.env`. Docker resolves group names against the image, which has no `video` or `render` entries, so a name fallback failed on `up`.
- Model load errors, and similar runner errors, are no longer flattened or cut short. The screen shows a short cause, a specific hint, and the key llama.cpp lines. `e` opens a scrollable view of the complete error (↑/↓, esc back). In chat, the same text is also added as a note so it can be copied from the transcript.
- Hints are chosen by cause: an unknown architecture or tokenizer means the runner's llama.cpp is too old and the Model Runner image should be updated; out of memory still suggests a smaller context, another target, or a smaller model; a missing or corrupt GGUF suggests a re-pull; a missing GPU backend points at the runner image and device passthrough; a timeout suggests trying again or checking the runner logs. The generic memory advice is no longer attached to every failure.
- Backends are configured as a list. A `backends:` key in the YAML file lists model servers (`name`, `type`, `url`, `default`, `manage_lifecycle`, `local_resources`, per-backend timeouts, and `api_key_env` or `api_key_file` for a key). The types are `dmr`, `llamacpp`, `openai` and `auto`, described below. Without a `backends:` key, a backend named `default` is built from `dmr.base_url` and the `DMR_*` variables, so existing setups need no change. `DEFAULT_BACKEND` picks the default by name. The list is written by the admin only.
- API keys are never read from the config file: an inline key field is a startup error, and a URL with a user name or password is refused. Keys come from a variable or a file, are held so they print as `***`, and are kept out of logs and errors.
- Each backend has its own GPU lock, session counter, unload on last exit, model-size reader, measured-usage file and pull queue. A backend with `local_resources: false` shows `remote backend` instead of the host GPU panel and skips the memory check. `manage_lifecycle: false` stops the app from unloading models on that server.
- New backend type `openai`: any server with the OpenAI-style `/models` and `/chat/completions` routes, such as a hosted API or a standalone llama.cpp server. It offers chat and the model list; the server loads and configures its own models, so load, unload, pull, context and placement controls and the host GPU panel are hidden for it. Per-backend settings: `api_key_env` or `api_key_file`, `stream_usage` (`auto` asks for token counts and stops asking if the server rejects the field), `context_window` for the gauge, `tls.ca_file`, `tls.insecure_skip_verify` and `allow_insecure_key`.
- One HTTP client is shared by the backends. It sends the key as a bearer token, verifies TLS, refuses to send a key over plain `http` to a host that is not loopback (unless `allow_insecure_key`), never follows a redirect to another host, follows no redirect at all when a key is set, and removes the key from errors and server replies. The `dmr` backend uses it too; its requests are unchanged, and a path on its URL is still ignored.
- Clearer errors for any backend: a rejected key (401, 403), an unknown model or a wrong URL (404), a rate limit (429, with `Retry-After`), a server that cannot be reached, a TLS certificate problem, and a refused redirect.
- New backend type `llamacpp` for llama.cpp's own server, `llama-server`. The mode is found on connect from `GET /props`. In router mode the model list shows each model's state, selecting a model loads it (`POST /models/load`) and waits until it is ready, and with `manage_lifecycle: true` the app unloads only the idle models it loaded itself. In single-model mode the one model is used as loaded. Both stream chat at `/v1/chat/completions`; the context gauge uses the server's per-slot context from `/props`, then `context_window`, then the model's trained maximum. There is no pull, no context or placement setting and no memory check before a load; `local_resources: true` shows the host GPU panel when the server runs on this host. Keys and TLS go through the shared client. Tested against llama.cpp build b12995.
- llama.cpp errors are named with hints for the server side: an unknown model, a model the router has not loaded, a failed load (the reason is in the server's log; out of memory or an architecture or pre-tokenizer the build does not know means updating llama.cpp or lowering the server's context), a request larger than the slot's context, a server still loading, and no free slot.
- The model list hides images up front for a model that the server reports as text-only (llama.cpp's `architecture.input_modalities` for a loaded model); other models keep the try-then-retry-without-images behaviour.
- Docs: a backends overview covers `dmr`, `llamacpp`, `openai` and `auto`, the picker keys `b` / `a` / `r`, `backend_policy`, security notes, and migration from `dmr.base_url`. The shipped compose files set `DMR_*`, which override the default backend when it is a `dmr` one.
- Compose examples for a standalone `llama-server` in router mode (`--models-dir`) next to ssh-llm-tui, using the official ggml-org images (`ghcr.io/ggml-org/llama.cpp:server-cuda` and `:server-rocm`), with NVIDIA and AMD variants, plus an OpenAI-compatible remote example that reads the key from a Docker secret (`api_key_file`). Values are placeholders.
- Backend screen: `b` on the welcome screen or the model list lists the backends with type, host, a health dot, what each offers and its model count. Enter binds the session to one. The choice is per SSH session; switching ends the chat on the old backend, and the old backend unloads only through its own session count and `manage_lifecycle`. `b` no longer pages the model list back; `pgup`, `←`, `h` and `u` still do.
- Health: the bound backend is checked when a session starts and every backend when the screen opens (cached for 30 seconds). The dot turns red when a model list or chat fails and green on the next success. It shows in the model list header (`Backend: name (type) · N models`) and the chat title.
- New `type: auto`: the URL is probed on first use (`/engines/v1/models` and `/engines/ps` for DMR, `/props` for llama.cpp, `/v1/models` for an OpenAI-style server) and the matching backend is built. A failed probe is tried again on the next call.
- New `backend_policy`: `custom_urls` (`off` by default, `allowlist` or `any`), `allow_hosts` (host, host:port, address or CIDR) and `probe_timeout`; env `ALLOW_CUSTOM_URLS` and `CUSTOM_URL_ALLOW_HOSTS`. `any` is refused at startup with `AUTH_MODE=open`.
- Custom URLs: with the policy on, `a` on the backend screen adds a model server for this session only, without a key. It is probed and the result shown before it can be used, and the first message to it asks for confirmation, naming the host. Every connection checks the resolved address when it is made: link-local and cloud metadata addresses are never reachable, loopback and private ranges only when listed, and a name that later resolves elsewhere (DNS rebinding) is refused. Proxy variables are ignored and redirects to another host are refused. At most four per session.
- Setting names and screen text no longer say "DMR" where they apply to any backend (`ConfiguresDMR` is `ConfiguresBackend`; "configured in DMR" reads "configured on the backend").
- Internal: the model server client now sits behind a backend interface (`internal/backend`) with optional capabilities (load, unload, configure, read context, running models, pull). The UI, pull manager and session tracker check a capability before using it. Docker Model Runner (`internal/backend/dmr`, formerly `internal/dmr`) was moved behind that interface first; the types above were added on top of it.

## 1.4.5

- Markdown replies start at the left edge, the same as raw text. Copying a code block no longer pastes the renderer's left margin in front of every line. Indentation that is part of the reply, such as nested YAML, is unchanged.

## 1.4.4

- The chat transcript scrolls one line at a time with ↑ and ↓. Shift, ctrl, and alt with the arrows still scroll where the terminal sends those sequences. On a Mac, Control+arrow is taken by Mission Control and Option does not send Alt, so the plain arrows are the binding that arrives. Page scrolling with `pgup`/`pgdn` and `ctrl+u`/`ctrl+d` is unchanged. ← and → stay in the input.
- The mouse wheel scrolls the transcript (three lines per tick) while the pointer is over it. Tracking is on for the chat screen and off on every other screen. `ctrl+g` turns it off so a normal drag selects text, and turns it back on. `alt+m` still toggles it. With tracking on, Shift-drag selects text.

## 1.4.3

- The chat transcript scrolls one line at a time with `ctrl+↑`/`ctrl+↓` and `alt+↑`/`alt+↓`. Page scrolling with `pgup`/`pgdn` and `ctrl+u`/`ctrl+d` is unchanged. Plain ↑/↓ stay with the input. Scrolling up still pauses follow as new tokens arrive; returning to the bottom resumes it.
- `alt+m` toggles mouse tracking on the chat screen so the wheel can scroll the transcript (three lines per tick, over the transcript or after a click in it). It is off by default so a normal drag still selects text for copy. With it on, most terminals still select with shift-drag; leave the chat screen or press `alt+m` again to turn tracking off.

## 1.4.2

- The top-right status is one table, right-aligned as a block: a `Host` row (RAM, CPU) and a row per GPU with aligned columns for name, VRAM, utilization, temperature and power. Rows no longer shift against each other on hosts with several GPUs or a lot of RAM.
- The block has the same height on every screen and never wraps. Narrow terminals shorten and then drop the GPU name, then power, temperature and load. The title is shortened before it can touch the block.
- `STATUS_ROWS` (default 4) caps the block; further GPUs are summed up as `+N more GPUs`. GPUs running a model come first.
- VRAM is shown in GiB on cards with 10 GiB or more (`1.0/24.0 GiB`). GPU utilization comes from `nvidia-smi` (`utilization.gpu`) and is left blank when the driver does not report it.

## 1.4.1

- Docker Hub screen: only `y` starts a pull; enter no longer confirms, so a repeated enter cannot queue a large download.
- Cancelling a pull says that DMR keeps the partial download for a resume. The README explains where it lives and when DMR removes it.
- Tags just pulled in the session are marked `✓ pulled` without leaving the screen; finished pulls show their size.
- Repositories that only hold safetensors builds are hidden with vLLM ones unless `HUB_ALL_TAGS=on`.
- The tag pane says `enter lists the tags` instead of a spinner while the search box has focus.
- The model list no longer keeps showing "Fetching models…" after the list arrived, and the empty list mentions `p`.

## 1.4.0

### Upload and download space

- `/uploads` and `/downloads` tmpfs sizes come from `UPLOADS_TMPFS_SIZE` and `DOWNLOADS_TMPFS_SIZE` (default `256m` each, was a fixed 512 MiB) in a compose `.env` file. See `.env.example`. tmpfs lives in host RAM and only uses what is stored.
- `UPLOAD_MAX_TOTAL_BYTES` and `DOWNLOAD_MAX_TOTAL_BYTES` default to 256 MiB per user (was 200 MiB). `UPLOAD_MAX_BYTES` stays 10 MiB per file.
- Every `*_BYTES` setting accepts sizes with a binary unit (`512k`, `256M`, `256MiB`, `1G`, `1.5G`) as well as plain bytes.
- At start the server warns when a per-user limit is larger than the filesystem that holds it.

### CPU and RAM in the panel

- The top-right panel shows a `System` column in front of the GPUs: total host CPU usage (`CPU 48%`) and RAM used out of the total (`RAM 32/126 GiB`), read from `/proc`. Coloured with the VRAM bands. `SYS_STATS=off` hides it.

### Context

- The chat title shows the context in use against the context size, for example `ctx 12.4k/32k 38%`. Counts come from the backend after each reply (`stream_options.include_usage`, or llama.cpp `timings`); `~` marks an estimate. The size is the chosen one, else the one configured in DMR, else the model maximum.
- `ctrl+x` opens a context panel with the size, tokens in use, the last reply's prompt, cached and reply tokens and speed, and an estimate per part. `r` resets the chat history (files stay) after y/n. `c` compresses: the model summarises older messages, the last `COMPRESS_KEEP_TURNS` exchanges stay, and the summary is sent with the system prompt.
- A request that no longer fits the context gets a hint to compress, reset or pick a larger context.
- New settings: `CONTEXT_USAGE`, `CONTEXT_WARN_PCT`, `COMPRESS_KEEP_TURNS`, `COMPRESS_PROMPT`.

### Files screen

- `ctrl+f` opens a full-screen files view instead of a few rows above the input. The left pane is the upload tree with sizes, tokens, include marks and edit marks; the right pane previews the selected file with line numbers (the edited version when it was changed), or an image's size, or a folder's totals. The header shows the space used against the per-user limit and the `scp` command.
- Keys: space include, `a`/`n` include or exclude all, `d` remove, `D` clear all after y/n, `tab` or enter switches panes, `e` opens the review screen at the selected file, `esc` back. Narrow terminals show one pane at a time.
- The chat keeps the one-line files summary. `FILES_BOX_ROWS` is ignored.

### Review screen

- `ctrl+e` uses the same two panes: changed files on the left, the diff of the selected file on the right, the download commands below.
- The diff compares the uploaded original with the newest version, so it shows everything that changed, accepted or not. `b` diffs a pending proposal against the accepted version instead.
- `d` (or `ctrl+r`) switches between the diff and the whole file with line numbers. `]`/`[` jump between hunks, tab or enter moves to the right pane to scroll.

### Docker Hub models

- `p` on the model list opens a Docker Hub screen: search the `ai/` namespace, list a repository's tags with their download size, and pull one into DMR. Pulled tags are marked. vLLM repos and MLX/safetensors tags are hidden (`HUB_ALL_TAGS=on` shows them).
- Before a pull the screen shows the download size, what queued pulls still need, the reserve (`MODEL_PULL_MIN_FREE`, 2 GiB) and the free space on the model disk (the filesystem behind `MODEL_STORE_PATH`). A pull that does not fit is refused.
- Pulls run in the background through `POST /models/create`, one at a time by default (`MODEL_PULL_CONCURRENCY`, up to 2), and keep going after the session ends. The queue is shared by all sessions with progress bars, speed and who started each pull; `c` cancels your own. Open to every user; `MODEL_PULL=off` hides it.
- New settings: `MODEL_PULL`, `HUB_URL`, `HUB_NAMESPACE`, `HUB_CACHE_TTL`, `HUB_ALL_TAGS`, `MODEL_PULL_CONCURRENCY`, `MODEL_PULL_MIN_FREE`, `MODEL_PULL_DIR`.

## 1.3.1

- The welcome banner is copied into the image at build time from `banner.txt`. It no longer depends on a host bind mount. Edit `banner.txt` and rebuild to customise it. `WELCOME_MESSAGE` is still the fallback when the file is missing, empty, or does not fit the terminal.

## 1.3.0

- The model can propose changes to uploaded files. With edit mode on (`EDIT_MODE`, default on while files are uploaded), the system prompt describes `SEARCH`/`REPLACE`, `WHOLE` and `DELETE` blocks, and each finished reply is scanned for them. Only the visible reply is read, never the reasoning.
- Matching is exact first, then tolerant of trailing whitespace, then of indentation, with the replacement re-indented. A block that matches nowhere or more than once is refused with the reason and the nearest lines. `WHOLE` rewrites need the file shown in full. Only text files, paths checked like uploads, `UPLOAD_MAX_BYTES` per file, `EDIT_MAX_FILES` per reply. Deleting is off by default (`EDIT_ALLOW_DELETE=false`); new files are allowed (`EDIT_ALLOW_NEW`).
- Uploads stay untouched. Accepted versions live in a per-session workspace, the next prompt uses them, and the file box marks edited files with `●`.
- Review screen on `ctrl+e`: coloured diff per file, `a`/`r` accept or reject one, `A`/`R` all, `u` undo, `v` revert to the original, `f` send refused blocks back to the model, `m` toggle edit mode.
- Downloads: `x` exports the changed and new files (`downloads/files/…`) plus a git-style `changes.patch`; `t` exports the whole uploaded folder with the changes merged as a `.tar.gz`. Fetch them with `scp -r user@host:downloads/files .`, `scp -O -r`, or `sftp` `get -r downloads`.
- The SFTP/SCP root now lists two folders, `uploads/` and `downloads/`. Uploads work as before, including `scp -r folder user@host:uploads/` and `host:/uploads`. `downloads/` is read-only for clients except delete, and is wiped like uploads: at process start and when the user's last TUI session ends. Uploading a top-level folder named `downloads` to the remote root is no longer possible; upload into `uploads/`.
- New settings: `EDIT_MODE`, `EDIT_PROTOCOL` (only `blocks` for now), `EDIT_MAX_FILES`, `EDIT_ALLOW_NEW`, `EDIT_ALLOW_DELETE`, `DOWNLOAD_DIR`, `DOWNLOAD_MAX_TOTAL_BYTES`, `DOWNLOAD_ARCHIVE` (`tar.gz`), `PUBLIC_HOST` and `PUBLIC_PORT` (used to print exact download commands).
- Compose mounts `/downloads` as a 512 MiB tmpfs.

## 1.2.0

- Uploads keep directories. `scp -r folder user@host:uploads/` stores each file under its relative path (`/uploads/<user>/folder/sub/file`). Works with the default SFTP-based `scp` and with the legacy protocol (`scp -O -r`), including a target that does not exist yet. `scp -r` downloads return the tree.
- SFTP: `mkdir`, listing any subdirectory, `stat`/`lstat` for files and directories, `rmdir` (whole tree), `rm` and `rename` of files and directories.
- Path checks per component: no `..`, absolute paths, empty components or control characters, at most 16 levels and 1024 bytes, and nothing is written through a symlink.
- New `UPLOAD_IGNORE` (default `.git,node_modules,.venv,__pycache__,.DS_Store`). Paths under those components are accepted, so a recursive upload of a Git checkout does not stop, and their data is discarded. One INFO log line per ignored directory.
- Higher limits: `UPLOAD_MAX_FILES` default 1000 (was 10). New `UPLOAD_MAX_TOTAL_BYTES` per user, default 200 MiB. `UPLOAD_MAX_BYTES` stays 10 MiB per file. A file over a limit is refused on its own with a log line naming the limit; nothing half written is stored. The compose tmpfs for `/uploads` is 512 MiB.
- New `UPLOAD_AUTO_INCLUDE` (default 20). New files are included automatically until that many are included or the token budget is reached; later files arrive excluded.
- File box: directory rows with included/total counts and tokens, space toggles a whole directory, `d` removes a directory tree, `g`/`G` jump to the top or bottom, and the title and summary show included tokens against the budget.
- The prompt labels files by relative path. Included files that do not fit the budget are named in a closing note. The attached-files list is capped at 100 names.
- SFTP sessions send an exit status, so `scp` in SFTP mode exits 0 after a successful upload instead of 1.

## 1.1.1

- `docker-compose.yml` sets fixed names: project `ssh-llm-tui`, container `ssh-llm-tui`, network `ssh-llm-tui-net`, volumes `ssh-llm-tui-hostkeys` and `ssh-llm-tui-fitdata`. They no longer depend on the checkout directory.
- Upgrading from an earlier compose file creates new volumes. The server host key is generated again, so SSH clients warn once about a changed host key; remove the old entry from `known_hosts`. Measured GPU usage starts empty. The old `<project>_hostkeys`, `<project>_fitdata` volumes and `<project>_default` network can be removed afterwards.

## 1.1.0

- Memory check before a model loads. The app estimates the memory a model needs (weights, KV cache for the chosen context, recurrent state of hybrid models, compute buffers, runtime overhead, plus 3 %; token embeddings stay in RAM as llama.cpp keeps them there) and compares it with the memory free on each GPU, or in RAM for the CPU target. A model that does not fit is not loaded. The screen shows the numbers per device and offers the largest context that fits, the CPU, unloading idle models, or another model.
- Multi-GPU aware: with several GPUs the check splits the model as llama.cpp does and requires every GPU to fit its share, not just the total.
- Context size picker (8k, 16k, 32k, 64k, 128k by default, capped by the model's trained context). The file context budget follows the chosen size.
- Target picker: all GPUs, a single GPU, or the CPU. Settings are sent through DMR's configure API (`POST /engines/_configure`, the same as `docker model configure`). A busy model (HTTP 409) gets a clear message instead of a failed load.
- Optional read-only mount of DMR's model store (`docker-model-runner-models`) for exact sizes from GGUF headers. Without it the check uses GPU memory measured on earlier loads, and asks before loading a model of unknown size (`FIT_CHECK=strict` refuses).
- `ctrl+o` in the chat changes context size or placement for the current model.
- New settings: `FIT_CHECK`, `FIT_MARGIN_MIB`, `FIT_MARGIN_PCT`, `CONTEXT_CHOICES`, `DEFAULT_CONTEXT`, `CONTEXT_SELECT`, `TARGET_SELECT`, `ALLOW_CPU`, `MODEL_STORE_PATH`, `KV_CACHE_TYPE`, `CPU_THREADS`, `FIT_USAGE_PATH`.
- The GPU poller also reads `memory.free`.

## 1.0.2

- New default GPU colour bands. Temperature: green below 40 °C, yellow from 40, orange from 60, red from 70. VRAM: green below 40 %, yellow from 40, orange from 60, red from 90. Power: green below 25 W, yellow from 25, orange from 100, red from 200. All bands can still be set through the `GPU_*` variables.
- The GPU name uses the terminal's default text colour instead of blue, so only the values change colour.

## 1.0.1

- Clients that pipeline concurrent SFTP writes, such as OpenSSH sftp, could store a truncated or corrupt upload. The upload buffer is locked and grows by doubling. SCP already reads one file as a single stream and is unchanged.
- The focused file box shows the selected file's note, including an image decode error or a skipped binary. A failed image decode is logged at WARN with the error text.

## 1.0.0

First public release. An SSH terminal UI for local models served by Docker Model Runner.

- Welcome screen, model picker, GPU warm-up, and streaming chat.
- Reasoning stays collapsed (`ctrl+t` expands it), including `<think>` tags.
- Finished assistant replies render as Markdown. `MARKDOWN=off` or `ctrl+r` shows the raw text.
- SCP and SFTP uploads on the same port and auth. Text, PDF, and DOCX can be included in the prompt. PNG, JPEG, WebP, and GIF are sent once as image parts when the model accepts them.
- GPU panel with per-device name, VRAM percent, temperature, and power, coloured by configurable bands.
- ASCII welcome banner, read on every welcome screen.
- `AUTH_MODE=open` or `authorized_keys`.
- The last session to exit unloads DMR runners. `ctrl+q` closes the session. `esc` on chat returns to the welcome screen.
