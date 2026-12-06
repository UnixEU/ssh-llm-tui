# ssh-llm-tui

SSH terminal chat for local or remote models. Connect with `ssh -p 2222 user@host` and you get this app instead of a shell. It talks to [Docker Model Runner](https://docs.docker.com/ai/model-runner/) (DMR), [llama.cpp](https://github.com/ggml-org/llama.cpp)'s `llama-server`, or any OpenAI-compatible HTTP API.

Version 1.5.1. The interface is a terminal UI, built with Go and the Charm stack (Wish, Bubble Tea, Lip Gloss, Bubbles). Released under the MIT license. See [LICENSE](LICENSE) and [CHANGELOG.md](CHANGELOG.md).

The container talks to model servers only over HTTP. It does not mount the Docker socket and it does not call the `docker` CLI, so it cannot start containers. On a DMR backend, models can be pulled through DMR's HTTP API from the Docker Hub screen (`p` on the model list), which can be turned off.

## Screenshots

Click a thumbnail to open the full-size image.

<table>
  <tr>
    <td align="center" width="50%">
      <a href="docs/screenshots/01-welcome.png"><img src="docs/screenshots/01-welcome-thumb.png" alt="Welcome screen" width="400"></a><br>
      <sub><b>1. Welcome screen.</b> The banner comes from the <code>banner.txt</code> file built into the image. The GPU panel in the top right shows VRAM, temperature and power draw.</sub>
    </td>
    <td align="center" width="50%">
      <a href="docs/screenshots/02-model-picker.png"><img src="docs/screenshots/02-model-picker-thumb.png" alt="Model picker" width="400"></a><br>
      <sub><b>2. Model picker.</b> Lists the models already pulled in Docker Model Runner. Going back to this screen unloads the previous model.</sub>
    </td>
  </tr>
  <tr>
    <td align="center" width="50%">
      <a href="docs/screenshots/03-chat-vision.png"><img src="docs/screenshots/03-chat-vision-thumb.png" alt="Chat with images" width="400"></a><br>
      <sub><b>3. Chat with images.</b> Seven screenshots uploaded over SCP and described by a vision model, with Markdown rendering and the reasoning collapsed.</sub>
    </td>
    <td align="center" width="50%">
      <a href="docs/screenshots/04-chat-reasoning.png"><img src="docs/screenshots/04-chat-reasoning-thumb.png" alt="Chat with reasoning expanded" width="400"></a><br>
      <sub><b>4. Reasoning expanded.</b> <code>Ctrl+T</code> shows the model's thinking above the final answer.</sub>
    </td>
  </tr>
</table>

## Requirements

- Docker Engine with Compose.
- Docker Model Runner already running on the host, with its API port **12434** published on `127.0.0.1` and on the docker0 gateway (`172.17.0.1` on a typical bridge).
- Models already pulled on the host. This app only lists and runs them:

  ```bash
  docker model pull ai/gpt-oss:20b
  docker model ls
  ```

- For the GPU panel on NVIDIA, the NVIDIA container toolkit on the host. Stats use `NVIDIA_DRIVER_CAPABILITIES=utility`. Inference stays with DMR. On AMD GPUs see [AMD GPUs](#amd-gpus); the panel is NVIDIA-only.
- Nothing in the compose file starts a second model runner.

From another container, `127.0.0.1:12434` is the container itself. Compose maps `host.docker.internal` to `host-gateway`, and the app uses `http://host.docker.internal:12434`.

## Tested with

Tested with Docker Engine 29.x, an NVIDIA RTX GPU, and Docker Model Runner (llama.cpp backend). The client follows the DMR v1.2.9 HTTP API (`/engines` prefix).

`go test ./...`, `go vet ./...`, and `go test -race ./...` cover the model list, warm, unload, streaming chat, uploads, the GPU panel, Markdown rendering, the GGUF header reader, the memory estimate and the configure calls.

## Quick start

```bash
docker compose build
docker compose up -d
ssh -p 2222 user@<host>
```

Any username is accepted. With the default `AUTH_MODE=open` there is no password and no key. OpenSSH completes the initial `none` authentication and drops you into the TUI. Your own shell comes back when you exit.

Screens:

1. Welcome. The copy comes from the mounted YAML, or from the built-in `banner.txt` when that art fits. Press a key.
2. Model list. Names are shown without a `docker.io/` prefix (`ai/gpt-oss:20b`). Requests to DMR still use the full id.
3. Context size (8k to 128k, capped by the model's trained context), then where to run it: all GPUs, one GPU, or the CPU. Each choice shows the estimated memory and whether it fits.
4. Memory check. The estimate per GPU (or RAM), the free memory and the verdict. A model that does not fit is not loaded; the screen offers the largest context that fits, the CPU, or another model.
5. The app sends the chosen settings to DMR (the same call as `docker model configure`), warms the model, then opens the chat.
6. Chat. Replies stream token by token. History stays in the SSH session.

If DMR returns an empty list, the model screen says so and tells you to pull a model on the Docker host, then press `r`.

A help bar sits on the last row of every screen. It wraps or shortens on a narrow terminal, and it is part of the layout so it cannot scroll off.

## AMD GPUs

`docker-compose.yml` is written for NVIDIA. On a host with an AMD GPU, use `docker-compose.amd.yml` instead. It keeps the same service, ports, volumes and settings; only the GPU device section is different. Do not start both files at once: they share the container name, network and volumes.

Requirements on the host:

- The `amdgpu` kernel driver, with `/dev/kfd` and `/dev/dri` present.
- A GPU that [ROCm supports](https://rocm.docs.amd.com/), or the Vulkan backend below for a wider set of cards.
- Your user in the `video` and `render` groups. Look the GIDs up with `getent group video render`, then `sudo usermod -aG video,render $USER` and log in again.

Docker Model Runner still runs on the host, not in this compose file. Install it with the ROCm llama.cpp backend:

```bash
docker model install-runner --backend llama.cpp --gpu rocm
```

That uses `docker/model-runner:latest-rocm`. If the card is not on ROCm's support list, install the Vulkan backend instead. That uses `docker/model-runner:latest` (Vulkan-backed; there is no `latest-vulkan` tag):

```bash
docker model install-runner --backend llama.cpp --gpu vulkan
```

For a consumer card that ROCm does not list, some hosts also need `HSA_OVERRIDE_GFX_VERSION` on the Model Runner container (for example `11.0.0` on many RDNA3 cards). Set that on DMR, not in this compose file. The same applies to `HIP_VISIBLE_DEVICES` or `ROCR_VISIBLE_DEVICES` if you need to pick a GPU.

Set `VIDEO_GID` and `RENDER_GID` in `.env` to the numeric host GIDs of the `video` and `render` groups before you start the TUI. They are required: Docker resolves group names against the image's `/etc/group`, which has no `video` or `render` entries, so a name fails on `up`. Look them up with `getent group video render`, or `stat -c %g /dev/dri/renderD128 /dev/kfd` if a group name is missing. See `.env.example`.

Then start the TUI:

```bash
docker compose -f docker-compose.amd.yml build
docker compose -f docker-compose.amd.yml up -d
```

The GPU panel and the live memory figures in the memory check read AMD GPUs from the first of these that works: `amd-smi` (`--json`), `rocm-smi` (`--json`), then the amdgpu driver's own files under `/sys/class/drm/card*/device` (`mem_info_vram_*`, `mem_info_gtt_*`, `gpu_busy_percent`, `hwmon`). The panel shows the name, VRAM used/total, load, temperature and power, as it does for NVIDIA.

- **What a stock container has.** The NVIDIA container toolkit injects `nvidia-smi` into a container; there is no AMD equivalent, and the runtime image has no Python or ROCm, so `amd-smi` and `rocm-smi` (Python tools) are not in it. The sysfs source needs nothing: `/sys` is visible in a container by default, and the `mem_info_*` files are world-readable. So with the shipped compose files, AMD GPUs are read from `/sys`. `AMD_SMI` and `ROCM_SMI` set the tool paths for an image that does have them.
- **Discrete cards** count VRAM only. A ROCm or Vulkan build keeps weights and KV cache in dedicated VRAM, and does not use the GTT pool for them.
- **APUs and other shared-memory GPUs** count VRAM + GTT, and are labelled `shared` in the panel and the context screen. An APU has a small carve-out of system RAM as VRAM and a much larger GTT pool, the system memory the GPU can address (about half of RAM by default; `amdgpu.gttsize` and `ttm.pages_limit` change it). llama.cpp's Vulkan backend sums both for an integrated GPU. A ROCm build sometimes sees only the carve-out, and then the figure is too optimistic: set `GPU_AMD_UNIFIED=off`. An APU is recognised by memory type when amd-smi reports one (DDR, LPDDR), else by a VRAM carve-out of 4 GiB or less beside a GTT pool at least twice its size. `GPU_AMD_UNIFIED=on` treats every AMD GPU as shared.
- **Several AMD GPUs.** Auto adds up the free memory of every card, and a second card gives a per-GPU target for each, as with NVIDIA.
- **`--device` names.** A single-GPU target sends `--device ROCm<n>` for AMD (`CUDA<n>` for NVIDIA). A Vulkan runner names devices `Vulkan<n>`: set `GPU_DEVICE_PREFIX=Vulkan`. GPU numbers follow amd-smi, or the order of the cards in `/sys`; llama.cpp numbers them in its own order, which normally matches.
- **When no source works,** the panel shows `GPU n/a`, and the context screen says `no GPU memory source found` with what it tried, instead of unknown sizes without a reason. The first reading and every change of source are also written to the log.
- `amd-smi` and `rocm-smi` start a Python process per sample, so `GPU_POLL_INTERVAL` costs more with them than with sysfs.

## Backends

A backend is one model server this app can talk to. A new SSH session starts on the default backend. Press `b` on the welcome screen or the model list to pick another for this session only.

### Types

| Type | Server | What the UI offers |
| --- | --- | --- |
| `dmr` | Docker Model Runner | Chat, model list, load and unload, context and placement, memory check, Hub pulls |
| `llamacpp` | llama.cpp's `llama-server`, in router or single-model mode (found on connect) | Chat and the model list; a router also loads and unloads. No pull, no context or placement picker, no memory check before a load. `local_resources: true` shows this host's GPU panel |
| `openai` | Any OpenAI-style `/models` and `/chat/completions` API | Chat and the model list only |
| `auto` | Unknown until the first use | Probes the URL and becomes one of the three above. `manage_lifecycle` defaults to off, and pulls are not offered. Set the type explicitly when you know it |

The admin writes the list under `backends` in the YAML file. Users cannot add to that list. They can add a keyless URL for their own session only when `backend_policy` allows it. Field-by-field settings, TLS and keys are under [Backend settings](#backend-settings) below.

### Local backend quick reference

[config.local-backends.example.yaml](config.local-backends.example.yaml) is a starting point for a native build. Keep the entries for the servers you run and mark one as the default. Use `CONFIG_PATH` to select the file. For Compose, use the backend service name and its internal port when both containers share a network. For a service on the Docker host, use `host.docker.internal` and the Compose `host-gateway` mapping on Linux. The service must listen on an address reachable from the app container.

| Server | Native app URL | Model ID | Additional actions |
| --- | --- | --- | --- |
| Docker Model Runner | `http://127.0.0.1:12434` | ID returned by DMR, such as `docker.io/ai/gpt-oss:20b` | Warm, unload, runtime configuration, fit check, Hub pull |
| vLLM | `http://127.0.0.1:8000/v1` | Served model name from `/v1/models` | Model listing and chat |
| Ollama | `http://127.0.0.1:11434/v1` | Local model tag from `/v1/models` | Model listing and chat |
| llama.cpp single-model | `http://127.0.0.1:8080` | Model ID or alias from `/v1/models` | Model listing and chat |
| llama.cpp router | `http://127.0.0.1:8081` when configured on that port | Router model ID | Load, plus unload when `manage_lifecycle: true` |

All five paths support streaming text. Reasoning and usage display depend on the response fields emitted by the server, and image input requires a compatible model and server. An Ollama endpoint on a trusted local connection normally uses no API key. For an authenticated vLLM or llama.cpp server, set `api_key_env` or `api_key_file`. Use TLS for keys sent to non-loopback hosts.

For a live check, record the server version and model ID, connect over SSH, select the backend with `b`, select its model, and send a short prompt. Check the streamed response, cancel another response, and verify any extra actions advertised by that backend. Use a dedicated test router if checking unload and a vision model if checking image input.

### Install models for local backends

The llama.cpp Compose stack starts a router with an empty model volume on its first run. The router lists GGUF files it discovers under `/models`. The app's Docker Hub picker is available with Docker Model Runner.

#### llama.cpp router in Compose

On the machine running Docker, download a GGUF to a staging directory with the [Hugging Face CLI](https://huggingface.co/docs/huggingface_hub/guides/cli). This example uses a small text model. Pick a quantization that fits your host.

```bash
hf download Qwen/Qwen2.5-0.5B-Instruct-GGUF \
  qwen2.5-0.5b-instruct-q4_k_m.gguf --local-dir ./model-staging

compose_file=docker-compose.llamacpp.yml
# For AMD, use compose_file=docker-compose.llamacpp.amd.yml
docker compose -f "$compose_file" cp \
  ./model-staging/qwen2.5-0.5b-instruct-q4_k_m.gguf llama-server:/models/
docker compose -f "$compose_file" restart llama-server
docker compose -f "$compose_file" logs --tail=50 llama-server
```

Run the copy after creating the stack. The named volume preserves the GGUF across container recreation. In the SSH UI, select the llama.cpp backend and press `r` in the model picker. For sharded GGUFs, supply every shard in the same model directory. For vision models, follow the model card for the matching projector and llama.cpp configuration.

If you use a host bind mount for `/models`, download directly into that host directory and restart the router. For standalone single-model mode, point `llama-server -m` at the downloaded GGUF and configure the TUI to use that server's address.

#### Ollama

Run the pull on the Ollama host. If Ollama runs in a container, run these commands inside it so they use the daemon's persistent model store.

```bash
ollama pull qwen2.5:0.5b
ollama list
```

Select the Ollama backend in the TUI and press `r` in the model picker. Use the exact tag shown by `ollama list`.

#### vLLM

Start vLLM with the Hugging Face model it should serve. vLLM downloads the weights into its cache on first start. Choose a model that fits the vLLM host's available accelerator memory.

```bash
vllm serve Qwen/Qwen2.5-0.5B-Instruct --served-model-name qwen2.5-0.5b
```

For offline preparation, run `hf download Qwen/Qwen2.5-0.5B-Instruct --local-dir ./qwen2.5-0.5b` first and pass the resulting directory to `vllm serve` in place of the repository ID. For containerized vLLM, mount the cache or model directory into the serving container. Gated repositories need Hugging Face access on the download host. Once the server is ready, refresh the vLLM backend in the TUI. A newly downloaded model appears once a vLLM instance serves it.

### Picker keys

| Key | Where | Action |
| --- | --- | --- |
| `b` | welcome, model list | open the backend screen |
| enter | backend screen | use the selected backend for this session (the chat on the old one ends) |
| `r` | backend screen | check every backend again (health is cached for 30 seconds) |
| `a` | backend screen | add a custom URL, only when `backend_policy.custom_urls` is `allowlist` or `any`. No key field; the URL is probed before it can be used |
| `e` / `d` | backend screen | edit or remove a custom URL. Admin backends cannot be changed |
| esc | backend screen | go back |

Switching is per SSH session. The old backend unloads only when this was its last session and `manage_lifecycle` allows it. Before the first message to a custom host, the chat asks once, naming the host.

### Policy and security

`backend_policy.custom_urls` is `off` by default. `allowlist` accepts only the hosts, `host:port` entries, addresses or CIDR ranges in `allow_hosts`. `any` accepts public hosts; loopback and private ranges still need a listing. `any` is refused at startup while `AUTH_MODE=open`. Link-local and cloud metadata addresses (including `169.254.169.254`) are never reachable. The resolved address is checked when each connection is made, so a name that later resolves elsewhere is still refused. Custom URLs never carry a key, ignore proxy environment variables, and never follow a redirect to another host. Chat text goes only to the backend the session is bound to, and only after confirmation for a custom host. The server log records backend names, model ids and the host of an added custom URL, not message bodies.

Env overrides: `ALLOW_CUSTOM_URLS` and `CUSTOM_URL_ALLOW_HOSTS`. See [Backend screen and custom URLs](#backend-screen-and-custom-urls) for the full rules.

### Migration from `dmr.base_url`

Existing setups need no change. With no `backends` key, a backend named `default` is built from `dmr.base_url`, `DMR_BASE_URL` and the `DMR_*` timeouts, with `manage_lifecycle` and `local_resources` both on, as in earlier releases.

To list servers explicitly, add a `backends` list and mark one `default: true` (or set `DEFAULT_BACKEND`). Then `dmr.*` in the file is ignored. `DMR_BASE_URL`, `DMR_REQUEST_TIMEOUT` and `DMR_WARM_TIMEOUT` still override the default backend, but only when that backend is type `dmr`. The startup log says so.

The shipped `docker-compose.yml` and `docker-compose.amd.yml` set those `DMR_*` variables. Leave them when the default backend is DMR; they override the URL and timeouts in the mounted YAML. Remove them (or do not add them) when the default is `llamacpp`, `openai` or `auto`, or they will either override a default dmr entry or be ignored with a warning.

### Compose examples

The default `docker-compose.yml` (NVIDIA) and `docker-compose.amd.yml` (AMD) start only ssh-llm-tui and talk to Docker Model Runner on the host.

For a standalone `llama-server` in router mode next to the TUI, use the official ggml-org images:

```bash
# NVIDIA (CUDA 12). CUDA 13: edit the image tag to server-cuda13.
docker compose -f docker-compose.llamacpp.yml build
docker compose -f docker-compose.llamacpp.yml up -d

# AMD (ROCm). Same VIDEO_GID and RENDER_GID as docker-compose.amd.yml.
# If the card is not on ROCm's list, change the image to
# ghcr.io/ggml-org/llama.cpp:server-vulkan.
docker compose -f docker-compose.llamacpp.amd.yml build
docker compose -f docker-compose.llamacpp.amd.yml up -d
```

`config.llamacpp.example.yaml` is mounted as the config. It points at `http://llama-server:8080` on the compose network. Put GGUF files in the `llama-models` volume, or bind a host folder over `/models` in the compose file (see the comments there). The server is started with `LLAMA_ARG_MODELS_DIR=/models` and no model path, which is router mode. The API is not published on the host unless you uncomment the `ports` entry. Do not start these together with `docker-compose.yml` or `docker-compose.amd.yml`: they share the container name, network and volumes.

For a remote OpenAI-compatible API, with the key in a Docker secret rather than the YAML file:

```bash
cp backend_api_key.example backend_api_key
# put the real key in backend_api_key, one line, then:
docker compose -f docker-compose.openai.yml build
docker compose -f docker-compose.openai.yml up -d
```

`config.openai.example.yaml` sets `api_key_file: /run/secrets/backend_api_key`. The compose file mounts `./backend_api_key` as that secret. `backend_api_key` is gitignored; do not commit a real key. The URL `https://api.example.com/v1` is a placeholder.


## Keys

| Key | Where | Action |
| --- | --- | --- |
| any key except esc | welcome | continue |
| esc | welcome, model list, loading | nothing (on the model list, esc still clears a filter) |
| esc | chat | unload models if this is the only session, then return to welcome. The SSH session stays open |
| enter | model list / chat | select a model, or send a line |
| ↑/↓, `j`/`k`, enter, esc | context and target pickers | choose, continue, go back |
| enter | memory check | load (only when it fits, or after `y`) |
| `y` | memory check | load a model whose memory need is unknown |
| `s` / `p` / `u` / `m` | memory check | use the largest context that fits / run on CPU / unload idle models and check again / back to the model list |
| `e` | memory check, model list, welcome, Docker Hub, and the full-error view | when a runner or load error is shown, open the complete error (scroll with ↑/↓, esc back). On Docker Hub this also works for a selected failed download |
| `ctrl+o` | chat | change context size or GPU/CPU for the current model |
| `r` | model list | refresh |
| `b` | welcome, model list | open the backend screen: pick the model server for this session. See Backend screen and custom URLs |
| ↑/↓, enter, `r`, `a`, `e`, `d`, esc | backend screen | choose, use for this session, check every backend again, add a custom URL (only when allowed), edit or remove a custom URL, go back |
| `p` | model list | search Docker Hub and pull a model in the background. See Docker Hub models |
| `ctrl+t` | chat | expand or collapse the latest reasoning block |
| `ctrl+r` | chat | switch assistant replies between rendered Markdown and raw text |
| `ctrl+n` | chat | unload runners and pick another model, even if other sessions are connected |
| `ctrl+f` | chat | open the files screen: the upload tree and a preview. See Uploads |
| `ctrl+x` | chat | context panel: size, tokens in use, last reply speed. `r` resets the history after y/n, `c` compresses it. See Context |
| `ctrl+e` | chat | open the review screen for file changes the model proposed: file list and diff side by side, `d` toggles diff and whole file. See Edits and downloads |
| `ctrl+c` | chat | cancel the reply in progress. It does not exit |
| ↑ / ↓ | chat | scroll the transcript one line. Shift, ctrl, and alt with the arrows do the same where the terminal sends them. ← / → stay in the input |
| `pgup` / `pgdn`, `ctrl+u` / `ctrl+d` | chat | scroll the transcript by half a page |
| `ctrl+g` | chat | turn mouse-wheel scrolling off or on. On while the chat screen is open. `alt+m` does the same |
| `ctrl+q` | every screen | unload if this is the last session, then close SSH |

A failed model load shows the cause and a hint that matches it (for example, an unknown architecture or tokenizer means the Model Runner image is too old). Press `e` to read and copy the complete error. A failed reply in chat also adds that text as a note in the transcript.

Closing the session, or the connection dropping, unloads every DMR runner when this was the last TUI session. SCP and SFTP are not counted. See Shared GPU.

Scrolling the chat transcript up pauses follow as new tokens arrive; scrolling back to the bottom resumes it. ↑ and ↓ scroll one line. The input is a single line, so those keys are not needed to move the cursor; ← and →, Home and End, and `ctrl+a` / `ctrl+e` do that. On a Mac, Control+↑ and Control+↓ are taken by Mission Control, and the Option key does not send Alt, so the plain arrow keys are the ones that arrive.

The wheel scrolls the transcript three lines per tick while the pointer is over it. Mouse tracking is on for the chat screen and turns off on the way out, so other screens keep normal selection. A drag selects text with the Shift key held (Terminal, iTerm2, Ghostty, and most other terminals). `ctrl+g` turns tracking off so a drag selects without Shift, and turns it back on. `alt+m` is the same toggle on a keyboard that has Alt.

The window can be resized. Finished assistant replies are rendered again at the new width.

## Configuration

`config.example.yaml` is the baked-in default and the file compose mounts at `/config/config.yaml`. Environment variables override the file. An empty variable does not override.

Settings ending in `_BYTES` accept plain bytes (`10485760`) or a size with a binary unit: `512k`, `256M`, `256MiB`, `256MB`, `1G`, `1.5G`. `k`, `M`, `G` and `T` are powers of 1024, with or without `B` / `iB`, the same way Docker reads a tmpfs size.

| Variable | Default | Purpose |
| --- | --- | --- |
| `SSH_HOST` | `0.0.0.0` | listen address |
| `SSH_PORT` | `2222` | listen port |
| `HOST_KEY_PATH` | `/data/hostkeys/ssh_host_ed25519_key` | persisted server host key |
| `AUTH_MODE` | `open` | `open` or `keys` |
| `AUTHORIZED_KEYS_PATH` | empty | required when `AUTH_MODE=keys` |
| `CONFIG_PATH` | `/config/config.yaml` | YAML file. A missing path is an error when this is set |
| `DMR_BASE_URL` | `http://host.docker.internal:12434` | DMR origin |
| `DMR_REQUEST_TIMEOUT` | `60s` | chat and list timeout |
| `DMR_WARM_TIMEOUT` | `10m` | model warm timeout |
| `DEFAULT_BACKEND` | empty | name of the backend a session starts on, when `backends` lists more than one |
| `ALLOW_CUSTOM_URLS` | `off` | `off`, `allowlist` or `any`: whether users may add their own model server URL for their session. See Backend screen and custom URLs |
| `CUSTOM_URL_ALLOW_HOSTS` | empty | comma-separated `host`, `host:port`, address or CIDR entries for custom URLs. Replaces `backend_policy.allow_hosts` |
| `WELCOME_TITLE` | `ssh-llm-tui` | welcome title when the banner is not shown |
| `WELCOME_MESSAGE` | see YAML | welcome text when the banner is not shown |
| `WELCOME_HINT` | press any key | line under the welcome text |
| `WELCOME_BANNER_FILE` | empty in YAML, `/usr/share/ssh-llm-tui/banner.txt` in the image | ASCII art, read on every welcome screen |
| `MODELS_TITLE`, `MODELS_EMPTY`, `MODELS_HINT`, `MODELS_LOADING` | see YAML | model list copy |
| `LOADING_TITLE`, `LOADING_MESSAGE` | see YAML | warm screen. `{model}` is replaced with the friendly name |
| `CHAT_TITLE`, `CHAT_PLACEHOLDER`, `SYSTEM_PROMPT`, `CHAT_YOU_LABEL` | see YAML | chat copy and the system prompt |
| `CONTEXT_USAGE` | `on` | ask the backend for token counts (`stream_options.include_usage`). `off` for backends that reject the field; llama.cpp timings still fill the gauge |
| `CONTEXT_WARN_PCT` | `80` | the context gauge shows `⚠ ctrl+x` from this share of the context |
| `COMPRESS_KEEP_TURNS` | `2` | exchanges kept verbatim when the history is compressed |
| `COMPRESS_PROMPT` | built in | instruction the model gets to summarise older messages |
| `MARKDOWN` | `on` | `on` renders finished assistant replies. `off` leaves them plain. `ctrl+r` toggles the session |
| `FOOTER_CHANGE`, `FOOTER_EXIT`, `FOOTER_SCROLL` | see YAML | accepted and ignored. The help bar is drawn by the app |
| `UPLOAD_DIR` | `/uploads` | on-disk root. Files live in `/uploads/<user>/<relative path>` |
| `UPLOAD_MAX_BYTES` | `10M` | per file (10 MiB) |
| `UPLOAD_MAX_FILES` | `1000` | files per username. Directories are capped at the same number |
| `UPLOAD_MAX_TOTAL_BYTES` | `256M` | total size of all files per username (256 MiB) |
| `UPLOAD_IGNORE` | `.git,node_modules,.venv,__pycache__,.DS_Store` | comma-separated path component names. Anything at or under such a component is accepted and discarded. `none` turns it off |
| `UPLOAD_AUTO_INCLUDE` | `20` | how many new files are included in the prompt automatically, within `CONTEXT_TOKEN_BUDGET` |
| `EDIT_MODE` | `on` | `on`: while files are uploaded, the model is told how to propose changes and replies are scanned for them. `m` on the review screen toggles it per session. `off` turns the feature off |
| `EDIT_PROTOCOL` | `blocks` | how edits are exchanged. `blocks` (SEARCH/REPLACE, WHOLE, DELETE blocks in the reply) is the only one so far |
| `EDIT_MAX_FILES` | `20` | files one reply may change |
| `EDIT_ALLOW_NEW` | `true` | the model may create new files |
| `EDIT_ALLOW_DELETE` | `false` | the model may propose deleting files |
| `DOWNLOAD_DIR` | `/downloads` | on-disk root for exports, `/downloads/<user>/` |
| `DOWNLOAD_MAX_TOTAL_BYTES` | `256M` | total size of one user's downloads (256 MiB) |
| `DOWNLOAD_ARCHIVE` | `tar.gz` | archive format of `t`. Only `tar.gz` |
| `PUBLIC_HOST` | empty | host name clients use to reach the server. Only used to print exact download commands; `host` when empty |
| `PUBLIC_PORT` | `SSH_PORT` | port clients use, for the same commands |
| `CONTEXT_TOKEN_BUDGET` | `8192` | rough byte/4 cap for included text. Once a context size is chosen, the cap is three quarters of it |
| `IMAGE_MAX_PX` | `1536` | longest side after downscale |
| `IMAGE_MAX_BYTES` | `2M` | encoded image payload cap |
| `FILES_BOX_ROWS` | `4` | accepted and ignored since 1.4.0. The files screen uses the full height |
| `VISION_MODELS` | empty | comma-separated globs that force an image attempt |
| `NON_VISION_MODELS` | empty | comma-separated globs that skip images |
| `GPU_STATS` | `auto` | `auto` or `off` |
| `GPU_POLL_INTERVAL` | `2s` | GPU poll, also the CPU/RAM sample interval |
| `SYS_STATS` | `on` | host CPU usage and RAM in the status block. `off` hides them |
| `STATUS_ROWS` | `4` | lines of the top-right status block (1–16); more GPUs show as `+N more GPUs` |
| `NVIDIA_SMI` | `nvidia-smi` | path to the binary |
| `AMD_SMI` | `amd-smi` | path to the AMD tool, tried when `nvidia-smi` is missing |
| `ROCM_SMI` | `rocm-smi` | path to the fallback AMD tool; sysfs is the last source |
| `GPU_AMD_UNIFIED` | `auto` | `auto`, `on` or `off`: count an AMD GPU's GTT pool as GPU memory. See AMD GPUs |
| `GPU_DEVICE_PREFIX` | empty | llama.cpp device-name prefix for a single-GPU target (letters only). Empty is `CUDA` for NVIDIA and `ROCm` for AMD; `Vulkan` for a Vulkan runner |
| `GPU_TEMP_WARN`, `GPU_TEMP_HOT`, `GPU_TEMP_CRIT` | `40`, `60`, `70` | °C colour bands |
| `GPU_POWER_WARN`, `GPU_POWER_HOT`, `GPU_POWER_CRIT` | `25`, `100`, `200` | watt colour bands |
| `GPU_MEM_WARN`, `GPU_MEM_HOT`, `GPU_MEM_CRIT` | `40`, `60`, `90` | VRAM percent colour bands |
| `FIT_CHECK` | `on` | `on`: refuse a model that does not fit and ask before loading one of unknown size. `strict`: refuse unknown sizes too. `off`: no check |
| `FIT_MARGIN_MIB`, `FIT_MARGIN_PCT` | `1024`, `5` | headroom kept free per GPU (and in RAM): the larger of the two |
| `CONTEXT_CHOICES` | `8k,16k,32k,64k,128k` | sizes offered by the context picker |
| `DEFAULT_CONTEXT` | `auto` | preselected size. `auto` is the largest that fits |
| `CONTEXT_SELECT`, `TARGET_SELECT` | `on` | show the context and GPU/CPU pickers |
| `ALLOW_CPU` | `on` | offer the CPU (system RAM) target |
| `MODEL_STORE_PATH` | empty, `/dmr-models` in compose | read-only mount of the DMR model store, used to read GGUF headers |
| `KV_CACHE_TYPE` | empty (f16) | optional llama.cpp KV cache type, e.g. `q8_0`, sent as `--cache-type-k/v` |
| `CPU_THREADS` | `0` | llama.cpp threads for the CPU target. `0` keeps the default |
| `FIT_USAGE_PATH` | `/data/fit/usage.json` | measured GPU usage per model, context and target. `off` keeps it in memory |
| `MODEL_PULL` | `on` | `p` on the model list: Docker Hub search and background pulls, for every user. `off` hides it |
| `HUB_URL`, `HUB_NAMESPACE` | `https://hub.docker.com`, `ai` | Hub API and the namespace searched |
| `HUB_CACHE_TTL` | `30m` | how long Hub listings are cached (anonymous clients are rate-limited) |
| `HUB_ALL_TAGS` | `off` | `on` also lists vLLM repos and MLX/safetensors tags, which the llama.cpp backend cannot run |
| `MODEL_PULL_CONCURRENCY` | `1` | pulls running at once, `1` or `2` (DMR runs at most two). The rest wait in the queue |
| `MODEL_PULL_MIN_FREE` | `2G` | space kept free on the model disk after the download and all queued ones |
| `MODEL_PULL_DIR` | `MODEL_STORE_PATH` | where the model disk's free space is read |

With `FIT_CHECK=off`, `CONTEXT_SELECT=off`, `TARGET_SELECT=off` and no `KV_CACHE_TYPE`, model selection works as in 1.0.x: warm only, no configuration call.

Warm, chat, and unload calls send the full model id from `GET /engines/v1/models`. The screen shows the name without a `docker.io/` prefix.

### Upload and download space

`/uploads` and `/downloads` are tmpfs mounts. A tmpfs lives in the host's RAM and only uses memory for what is stored, so an empty mount costs nothing. Both mounts are shared by all users; the `*_MAX_TOTAL_BYTES` limits apply per user inside them.

Sizes come from a `.env` file next to `docker-compose.yml`, which compose reads automatically. Copy `.env.example` to `.env` and adjust:

```bash
cp .env.example .env
# UPLOADS_TMPFS_SIZE=1g
# UPLOAD_MAX_TOTAL_BYTES=512M
docker compose up -d
```

| Variable | Default | Purpose |
| --- | --- | --- |
| `UPLOADS_TMPFS_SIZE` | `256m` | size of the `/uploads` tmpfs (compose only) |
| `DOWNLOADS_TMPFS_SIZE` | `256m` | size of the `/downloads` tmpfs (compose only) |
| `UPLOAD_MAX_TOTAL_BYTES` | `256M` | per-user upload total |
| `DOWNLOAD_MAX_TOTAL_BYTES` | `256M` | per-user export total |
| `UPLOAD_MAX_BYTES` | `10M` | largest single file |

Size the tmpfs for the users who upload at the same time: two users at the full 256 MiB need a 512 MiB mount. At start the server logs a warning when a per-user limit is larger than the mount that holds it, for example `UPLOAD_MAX_TOTAL_BYTES is 1 GiB, but /uploads holds only 256 MiB`. Without compose, mount any directory and set the limits as usual.

### DMR base URL

```yaml
extra_hosts:
  - "host.docker.internal:host-gateway"
  - "model-runner.docker.internal:host-gateway"
```

| From | URL |
| --- | --- |
| this container (default) | `http://host.docker.internal:12434` |
| same container, bridge IP directly | `http://172.17.0.1:12434` |
| the Docker host | `http://127.0.0.1:12434` |

`model-runner.docker.internal` without a port is the Docker Desktop name. On Docker Engine the port is 12434, so use `http://model-runner.docker.internal:12434` if you prefer that hostname. Do not point the container at `127.0.0.1:12434`.

### Backend settings

See [Backends](#backends) for the overview, picker keys, policy, migration from `dmr.base_url` and the compose examples. This section is the field reference.

By default the `dmr` block above defines one backend, named `default`, and nothing else is needed. To describe the model servers explicitly, list them under `backends` in the YAML file. Only the admin writes this list. Users pick from it with `b`; they can add a server of their own only when `backend_policy` allows it, and only for their session (see Backend screen and custom URLs).

```yaml
backends:
  - name: local-dmr
    type: dmr
    url: http://host.docker.internal:12434
    default: true
    manage_lifecycle: true
    local_resources: true
```

| Field | Default | Purpose |
| --- | --- | --- |
| `name` | required | unique name, 1-40 letters, digits, `.`, `-` or `_` |
| `type` | required | `dmr`, `llamacpp`, `openai` or `auto`. `auto` probes the URL on first use and becomes one of the other three (see below) |
| `url` | required | `http` or `https` address. No user name, password, query or fragment. `dmr` takes the origin. `llamacpp` takes the address `llama-server` answers on, such as `http://llama.example.internal:8080`; a trailing `/v1` is dropped and a reverse-proxy path is kept. `openai` takes the API base up to `/v1`, and `/models` and `/chat/completions` are appended |
| `default` | only entry | the backend a session starts on. Exactly one, unless there is a single entry or `DEFAULT_BACKEND` names it |
| `manage_lifecycle` | `true` for `dmr`, `false` otherwise | the app may unload models when the last session ends and on `ctrl+n`. Set `false` for a server other clients share. On a `llamacpp` router only the models this app loaded are unloaded |
| `local_resources` | `false` | the server runs on this host, so the GPU panel and the memory check apply. Set `true` for a runner on this host |
| `request_timeout`, `warm_timeout` | `60s`, `10m` | per-backend timeouts |
| `api_key_env`, `api_key_file` | none | name of an environment variable, or path of a file such as a Docker secret, that holds an API key. Sent as `Authorization: Bearer`. `llamacpp` (for `--api-key`) and `openai`; `dmr` takes none |
| `stream_usage` | `auto` | `auto`, `on` or `off`: ask for token counts (`stream_options.include_usage`). `auto` asks, and stops asking after the server rejects the field with a 400 that names it. When unset, `CONTEXT_USAGE=off` means `off` |
| `context_window` | none | context size in tokens for the gauge when the server cannot report it: always for `openai`, and for a `llamacpp` router model that is not loaded yet. Not for `dmr` |
| `tls.ca_file` | none | PEM bundle trusted in addition to the system roots. `https` only |
| `tls.insecure_skip_verify` | `false` | turn certificate checks off. Not advised; logged at startup |
| `allow_insecure_key` | `false` | allow the key over plain `http` to a host that is not loopback |

Rules:

- With no `backends` key, the `default` backend is built from `dmr.base_url`, `DMR_BASE_URL` and the `DMR_*` timeouts, and behaves as in earlier releases (`manage_lifecycle` and `local_resources` are both on).
- With `backends` set, `dmr.*` is legacy and ignored. `DMR_BASE_URL`, `DMR_REQUEST_TIMEOUT` and `DMR_WARM_TIMEOUT` then override the default backend only, and only when it is a `dmr` backend. The startup log says so.
  The shipped `docker-compose.yml` and `docker-compose.amd.yml` set those `DMR_*` variables, so they override the default dmr backend's URL and timeouts in the mounted YAML. Remove those lines when the default backend is not `dmr` (the llama.cpp and OpenAI compose examples already omit them).
- An `openai` backend offers chat and the model list. The server loads and configures its own models, so there is no load, unload, pull, context or placement setting, `local_resources` and `manage_lifecycle: true` are refused for it, the Hub search and `ctrl+o` are hidden, `ctrl+n` goes back to the list, and the GPU panel is replaced by `remote backend`. The context gauge shows the percentage only when `context_window` is set.
- A `llamacpp` backend talks to llama.cpp's own server, `llama-server`, and finds out on the first model list which mode it runs in, from `GET /props` (a router answers with `role: router`):
  - Router mode (`--models-dir`, `--models-preset` or the model cache, no `-m`): the list comes from `GET /models` with each model's state (`loaded`, `loading`, `sleeping`, `failed to load`); downloads in progress are left out. Selecting a model loads it with `POST /models/load` and waits until the router reports it `loaded` (up to `warm_timeout`). With `manage_lifecycle: true`, `ctrl+n` and the last session leaving unload with `POST /models/unload`, but only models this app loaded and that are not serving a request (`/slots`); models loaded by anyone else are left alone.
  - Single-model mode (`-m`): the one model from `GET /v1/models`. It is loaded already, so selecting it goes straight to chat, and there is nothing to unload.
  - Both modes: chat at `/v1/chat/completions`; the context gauge uses the per-slot context from `GET /props` (`--ctx-size` divided by `--parallel`), asked of a router child with `?model=…&autoload=false` so it never loads a model. Without it, `context_window` is used, then the model's trained maximum.
  - There is no pull, no context or placement setting (the server's arguments or preset file fix them), and no memory check before a load: the server has its own (`--models-memory-margin`). `local_resources: true` shows this host's GPU panel when the server runs here.
  - Failures are named: an unknown model, a model the router has not loaded (`--no-models-autoload`), a load that failed (the reason, such as out of memory or an architecture or pre-tokenizer the build does not know yet, is in the server's log), a request larger than the slot's context, a server still loading, and no free slot. Hints point at the server's settings and at updating llama.cpp. Tested against llama.cpp build b12995.
- A key is sent over `https`, or over `http` to `localhost` and other loopback addresses. Over plain `http` to any other host it is refused at startup unless `allow_insecure_key: true`.
- A redirect to another host is never followed. When a key is set no redirect is followed at all, so the key is never sent anywhere else. Without a key, redirects inside the same origin are followed (up to five).
- Failures are named: a rejected key (401, 403), an unknown model or wrong URL (404), a rate limit (429, with `Retry-After`), a server that cannot be reached, a certificate problem, and a refused redirect each get a short cause and a hint. `e` shows the full error with any echoed key replaced by `***`.
- A key is never written in the file. A field named `api_key`, `key`, `token`, `password` and similar is refused, and so is a URL with a user name or password. Keys are read once at startup, print as `***`, and are left out of logs and error messages. A key file is read as is; Docker secrets are mounted world-readable, so its mode is not checked. Keep the file out of the image and the repository. With compose, pass the variable through `environment:` or mount a `secrets:` file; the shipped files forward neither.
- A `type: auto` backend is probed on its first model list or chat, in this order: `GET /engines/v1/models` and `GET /engines/ps` answer (`dmr`); `GET /props` answers with llama-server settings (`llamacpp`, router or single model); `GET /models` under the URL's `/v1` returns an OpenAI-style list (`openai`). Otherwise the error names the status and the first line of the reply, with any key removed. A failed probe is tried again on the next call. The probe has `backend_policy.probe_timeout` (default `5s`). With a key set, the `dmr` step is skipped, since DMR takes no key. `manage_lifecycle` defaults to `false` for `auto`, and pulls are not offered; set the type explicitly when you know it.
- A new session starts on the default backend, and `b` switches it. Each backend has its own GPU lock, session count, model-size reader, measured-usage file (the default keeps `FIT_USAGE_PATH`; another backend adds its name before the extension) and pull queue.
- Features follow what the backend offers: no pull hides the Hub search, no unload turns `ctrl+n` into "back to the list", and a backend without `local_resources` shows `remote backend` in place of the GPU panel and skips the memory check. The context and target pickers still apply, since they configure the server over HTTP.

### Backend screen and custom URLs

`b` on the welcome screen or the model list opens the backend screen. Each row shows the backend's name, type (with the llama.cpp mode and build once known), host, a health dot, what it offers (`[load]`, `[unload]`, `[ctx]`, `[running]`, `[pull]`, `[local]`), and its model count. A backend with `tls.insecure_skip_verify` is flagged. Enter binds the session to the selected backend and opens its model list; `r` checks every backend again.

- The binding is per SSH session. Switching ends the chat and the model on the old backend for this session. The session moves from the old backend's session count to the new one's, so the old backend unloads only when this was its last session and its `manage_lifecycle` allows it. Other sessions are not affected.
- Health: the bound backend is checked when the session starts, and every backend when the screen opens. A result is reused for 30 seconds. Green means the last model list or chat worked, red that it failed (until the next success), and an empty dot that nothing has been checked yet. The dot is shown in the model list header and in the chat title.
- The model list header reads `Backend: name (type) · N models`.

Custom URLs are off by default. The admin turns them on in the YAML file or with `ALLOW_CUSTOM_URLS` and `CUSTOM_URL_ALLOW_HOSTS`:

```yaml
backend_policy:
  custom_urls: allowlist   # off (default) | allowlist | any
  allow_hosts:             # host, host:port, address or CIDR
    - llm.example.com
    - 198.51.100.0/24
  probe_timeout: 5s
```

- `allowlist`: only listed hosts and ranges can be added.
- `any`: any public host. Loopback, private ranges (`10/8`, `172.16/12`, `192.168/16`, `100.64/10`, `fc00::/7`) and container networks are still refused unless `allow_hosts` lists them. `any` is refused at startup while `AUTH_MODE=open`, since anyone who can connect could then make the server send requests to any host.
- Never reachable, whatever is listed: link-local addresses (`169.254.0.0/16`, `fe80::/10`, including the cloud metadata address `169.254.169.254`), other metadata addresses, unspecified, multicast, broadcast and reserved addresses.
- The address is checked when the connection is made, on every connection, so a name that later resolves to a refused address (DNS rebinding) is still refused. Proxy variables are ignored for custom URLs, a redirect to another host is never followed, error replies are size-limited, and the backend screen shows a status rather than a reply body.
- With custom URLs on, `a` on the backend screen adds one: a URL and a type (`auto` by default; tab changes it). There is no key field: a custom URL never carries a key, since keys belong to admin backends only. The server is probed first and the result (type, version, model count) is shown; a second enter uses it. `e` edits and `d` removes a custom entry; admin entries cannot be changed. A session holds at most four, they are kept in memory only and end with the session.
- Before the first message to a custom URL, the chat asks once, naming the host, whether to send: chat text and the content of included uploaded files go to that host. `n` keeps the text unsent.
- A custom URL never unloads models, never pulls, and never shows this host's GPU panel or runs the memory check.

## Auth and the host key

`AUTH_MODE=open` is for a trusted LAN. Anyone who can open TCP 2222 gets a session that can load models and use the GPU. Key auth is the setup to use once the port is reachable beyond that LAN.

In open mode, the client-supplied SSH username identifies the workspace. In key mode, configure named accounts for a shared deployment. Each login has its own key file and workspace. Multiple keys in the same file share that account.

```yaml
server:
  auth_mode: keys
  accounts:
    alice:
      authorized_keys_path: /config/keys/alice
      max_generations: 1
      allow_pull: true
      allow_unload: false
```

Connect as `alice` using one of that account’s keys. In Compose, set `AUTH_MODE=keys` on the app service and mount each account’s key file read-only. Account names use lowercase ASCII letters, digits, hyphens, and underscores. Use plain public-key lines in account files. A generation limit of zero is unlimited. Pull and user-initiated unload permissions default to false for named accounts. Automatic last-session cleanup still follows the backend's lifecycle setting.

The legacy single `authorized_keys_path` or `AUTHORIZED_KEYS_PATH` configuration still accepts any login name. It now uses the authenticated public key as the workspace identity. Use named accounts to explicitly share a workspace across keys. Workspaces are temporary. Download files and exports before changing auth configuration, then upload them to the intended account. Keep key files outside version control.

The server host key is written to the `ssh-llm-tui-hostkeys` volume (`/data/hostkeys/ssh_host_ed25519_key`) so clients do not see a host-key change on every restart. The process runs as uid 65532. A new named volume picks up that ownership from the image. A bind mount must be writable by uid 65532:

```bash
mkdir -p data/hostkeys
sudo chown 65532:65532 data/hostkeys
```

## Welcome banner

`banner.txt` is copied into the image at `/usr/share/ssh-llm-tui/banner.txt`. The image and the compose file set `WELCOME_BANNER_FILE` to that path. Edit `banner.txt` and rebuild to customise the art. The welcome screen reads the file every time it is drawn. The art is centered and coloured. Inner spaces are kept. Trailing blank lines are dropped. When the file is present and the art fits, the welcome screen shows that art, with the GPU panel at the top when stats are available. The title and `WELCOME_MESSAGE` are used when the file is missing, empty, or wider than the terminal. Compose leaves `WELCOME_MESSAGE` commented so a session with `banner.txt` stays on the art.

To use a different file without rebuilding, point `WELCOME_BANNER_FILE` at it, or bind-mount a file over `/usr/share/ssh-llm-tui/banner.txt`. A commented example is in the compose file. Editors that replace the inode (`vim` with `backupcopy=no`, `sed -i`) can break a single-file bind mount; set `:set backupcopy=yes` in vim, or mount a directory instead.

## Uploads

Image preparation accepts up to 16 million source pixels before downscaling. PDF text extraction accepts up to 200 pages, and PDF output and the main DOCX XML entry each have an 8 MiB limit. Files that exceed an extraction limit remain available for transfer and show an extraction note. The server processes up to two uploads at a time. Retry if the processing slots are busy.

SCP and SFTP listen on the same port and use the same auth as the TUI.

```bash
scp -P 2222 notes.txt user@host:uploads/
scp -P 2222 -r folder user@host:uploads/
sftp -P 2222 user@host
```

`host:uploads/` and `host:/uploads` are the per-user upload directory. Uploading to the remote root (`host:`) lands there too, as before. Listing the root shows two folders, `uploads/` and `downloads/` (see Edits and downloads). `downloads/` is read-only for clients, apart from deleting. Nothing else is writable. Because of that, a top-level folder can no longer be named `downloads` when uploading to the root; upload to `host:uploads/` instead.

Directories are kept. `scp -r folder user@host:uploads/` stores every file under its relative path, for example `folder/src/main.go`, on disk as `/uploads/<user>/folder/src/main.go`. As with any scp server, a target that does not exist yet (`host:uploads/newname`) becomes the top directory. Both modes work: the default SFTP-based `scp` of current OpenSSH, and the legacy protocol with `scp -O -r`. Over SFTP you can `mkdir`, `ls` any subdirectory, `rename`, `rm` and `rmdir` (which removes the whole tree). Downloads work too: `scp -P 2222 -r user@host:uploads/folder .`.

Each path component is checked: `..`, absolute paths, empty components and control characters are refused, paths are at most 16 levels deep and 1024 bytes long, and nothing is written through a symlink.

Uploading a whole Git checkout is the intended use. Components listed in `UPLOAD_IGNORE` (default `.git`, `node_modules`, `.venv`, `__pycache__`, `.DS_Store`) are accepted, so `scp -r` does not stop, but their data is dropped and does not count toward the limits. The server logs one INFO line per ignored directory.

Limits are per username: `UPLOAD_MAX_BYTES` per file (10 MiB), `UPLOAD_MAX_FILES` files (1000) and `UPLOAD_MAX_TOTAL_BYTES` in total (256 MiB). A file over a limit is refused on its own and logged at WARN with the name of the variable, for example `limit of 1000 files per user reached (UPLOAD_MAX_FILES)`. Files already stored stay as they are and a refused file never lands half written. In SFTP mode `scp` reports the failed file and goes on with the rest. The legacy protocol (`scp -O`) has no per-file error, so it stops at the first refused file.

FileZilla and WinSCP work over SFTP to port 2222. Plain text, Markdown, source, CSV, JSON, YAML, and logs are included as UTF-8. DOCX text is read from `word/document.xml`. PDF text is extracted with a pure-Go reader. A scanned PDF has no text layer, so the box shows that nothing could be extracted. There is no OCR.

On the chat screen one line above the input sums up the uploads: `files: 7 (3 incl, ~2.1k/8.2kt, 2 img) — ctrl+f`: files, included files, the included token estimate against the context budget (`over` when it does not fit), and images.

`ctrl+f` opens the files screen. The header line shows the space used against `UPLOAD_MAX_TOTAL_BYTES`, the prompt gauge and the `scp` command. The left pane is the upload tree: directory rows (`folder/`, then its files indented) with `included/total` and the included tokens of everything below, file rows with size and tokens, `img` and the sent size for images, `!` for a file with a note and `●` for a file changed in the edits. The right pane previews the selected file with line numbers (the edited version when it was changed), an image's size, or a folder's totals. On a terminal narrower than 72 columns one pane is shown at a time.

| Key | Action |
| --- | --- |
| `j`/`k`, arrows, pgup/pgdn, `g`/`G` | move in the list, or scroll the preview |
| `tab`, enter, `l`/`h` | switch between the list and the preview |
| space | include or exclude a file, or every file under a directory (all on, or all off when all were on) |
| `a` / `n` | include / exclude every file |
| `d` | remove the selected file or directory tree |
| `D` | remove every file and the edits after a y/n confirm |
| `e` | open the review screen (`ctrl+e`) at the selected file |
| `esc`, `ctrl+f` | back to the chat |

New uploads are included automatically until `UPLOAD_AUTO_INCLUDE` (default 20) files are included or the included text would pass `CONTEXT_TOKEN_BUDGET`. The first file is always included. After that, new files arrive excluded (`✗`), so a large tree does not flood the prompt; include the directories you need with space. Included files are sent in path order. When they do not all fit the budget, the first file that does not fit is cut, and the prompt ends with a note naming the files that were left out. The prompt lists included files by their relative path.

PNG, JPEG, WebP, and GIF (first frame) are detected by magic bytes. They are scaled so the long side is at most `IMAGE_MAX_PX` (default 1536) and re-encoded under `IMAGE_MAX_BYTES` (default 2MiB). The row shows `img` and the sent dimensions, for example `img 1920x1080  307 KiB`. Text files still show size and `~Nt`.

Included images go out once, on the next user message, as OpenAI content parts (`image_url` data URLs) on `POST /engines/v1/chat/completions`. Text-only messages stay a JSON string. Later turns do not send the base64 again. The row says `sent`. Include the file again to send it on a later message. The prompt also lists attached names. Text bodies stay under `CONTEXT_TOKEN_BUDGET` (default 8192).

DMR's model list does not say whether a model can see images. This app still tries. If the backend returns an HTTP error that mentions images, vision, multimodal, or mmproj, the chat shows `This model does not accept images (no vision/mmproj). Text was sent without images.` and resends that message as text. The session remembers that model. `NON_VISION_MODELS` (comma-separated globs) skips the image attempt. `VISION_MODELS` forces the attempt.

llama.cpp accepts images when that model was loaded with an mmproj (a vision projector). `docker model inspect <model>` is the check: look for an mmproj file, a vision projector, or a VL / vision tag. A text quant such as `ai/qwen3.8:27b-q4_K_M` needs that projector in the model card. `ai/gpt-oss:20b` is a text model. vLLM vision models use the same `/engines/v1` path when DMR routes them there.

Bytes are stored under `UPLOAD_DIR` (default `/uploads/<user>/`), which compose mounts as a tmpfs of `UPLOADS_TMPFS_SIZE` (default 256 MiB). See [Upload and download space](#upload-and-download-space). The directory is emptied when the process starts and when that user's last TUI session ends. Open the TUI first, upload, and work with the files in that session.

## Edits and downloads

With files uploaded, the model can propose changes to them. You review each change in the TUI, then download the result with `scp` or `sftp`. Your uploads are never modified: accepted versions live in a per-session workspace, and the next prompt sends those versions instead of the originals.

Edit mode is on by default while files are uploaded (`EDIT_MODE`). The system prompt then explains the block format below, and every finished reply is scanned for blocks. Only the visible reply is read, never the reasoning. The chat header shows `EDIT`, and `EDIT · N to review` when changes wait for review.

```
FILE: src/main.go
<<<<<<< SEARCH
	fmt.Println("hi")
=======
	fmt.Println("hello")
>>>>>>> REPLACE

FILE: docs/NOTES.md
<<<<<<< WHOLE
# Notes
>>>>>>> WHOLE

FILE: old.txt
<<<<<<< DELETE
>>>>>>> DELETE
```

- `SEARCH`/`REPLACE` changes part of a file. Several blocks may follow one `FILE:` line. The search text is matched exactly first, then ignoring trailing whitespace, then ignoring indentation (the replacement is re-indented to match). A block that matches nowhere, or more than once, is refused with the reason and the nearest lines.
- `WHOLE` creates a file (`EDIT_ALLOW_NEW`) or rewrites one. A rewrite is refused unless the model was shown that file in full, not cut by the token budget.
- `DELETE` is refused unless `EDIT_ALLOW_DELETE=true`.
- Blocks may sit inside code fences. Paths go through the same checks as uploads. Only text files are edited; images, PDF and DOCX are refused. A changed file must stay under `UPLOAD_MAX_BYTES`, and a reply may change at most `EDIT_MAX_FILES` files.

After a reply, a note in the chat sums up the proposal, for example `Proposed changes to 2 files (1 new); 1 block could not be applied`. `ctrl+e` opens the review screen. The left pane lists the changed files; the right pane shows the coloured diff of the selected one, from the uploaded original to the newest version (the pending proposal, or the accepted version). The download commands are below. Narrow terminals show one pane at a time.

| Key | Action |
| --- | --- |
| ↑/↓, `j`/`k`, `g`/`G`, `n`/`p` | select a file |
| `d` (or `ctrl+r`) | switch the right pane between the diff and the whole file with line numbers, like `ctrl+r` switches raw and rendered replies in the chat |
| `b` | for a pending change to a file that was already changed: diff against the accepted version instead of the upload, to see only what the new proposal changes |
| tab, enter | move to the right pane and back. There `j`/`k` scroll; pgup/pgdn scroll in either pane |
| `]` / `[` | next or previous hunk |
| `a` / `r` | accept or reject the selected change |
| `A` / `R` | accept or reject all pending changes |
| `u` | undo the last accepted change of the file (it goes back to pending) |
| `v` | revert the file to the uploaded original |
| `f` | send the refused blocks back to the model with the reasons, so it can try again |
| `x` | export the changed and new files plus `changes.patch` to `downloads/` |
| `t` | export the whole uploaded folder with all accepted changes merged, as one `.tar.gz` |
| `m` | turn edit mode off or on for this session |
| `esc`, `ctrl+e`, `q` | back to the chat (`esc` in the right pane goes back to the list first) |

A newer proposal for a file replaces an older one that is still pending. Accepting a change that was built on an older version of the file is refused; ask again.

Exports land in `/downloads/<user>/`:

- `files/` holds the changed and new files under their upload paths, for example `files/project/src/main.go`.
- `changes.patch` is a git-style unified diff of all accepted changes. When everything was uploaded as one folder, paths are relative to that folder, so apply it inside your checkout.
- `t` writes `<folder>.tar.gz` (or `uploads.tar.gz` when the uploads are not a single folder).

The review screen prints the exact commands. Set `PUBLIC_HOST` (and `PUBLIC_PORT` when clients use another port) so they are ready to paste; otherwise they say `host`.

```bash
scp -P 2222 -r user@host:downloads/files .
scp -P 2222 user@host:downloads/changes.patch . && git apply changes.patch
scp -P 2222 user@host:downloads/project.tar.gz . && tar xzf project.tar.gz
scp -P 2222 -O -r user@host:downloads .        # legacy scp protocol
sftp -P 2222 user@host                          # then: get -r downloads
```

Clients can read and delete in `downloads/`, but not write, create directories or rename. Downloads are wiped exactly like uploads: when the process starts and when that user's last TUI session ends, so download before you close the TUI. The edit workspace lives in memory and ends with it. `DOWNLOAD_MAX_TOTAL_BYTES` caps one user's exports; compose mounts `/downloads` as a tmpfs of `DOWNLOADS_TMPFS_SIZE` (default 256 MiB).

Small models follow the format less reliably, and larger edits need context: raise `CONTEXT_TOKEN_BUDGET` and pick a larger context size so the model sees whole files. Tool calling is not used yet; DMR vision models often lack it, and the text blocks work with any chat model. `EDIT_PROTOCOL` is there to add it later.

## GPU panel

Every screen keeps a status block in the top-right. One poller serves every session (`GPU_POLL_INTERVAL`, default 2s). `GPU_STATS=off` hides the GPU rows. If no GPU source works (`nvidia-smi`, `amd-smi`, `rocm-smi`, amdgpu sysfs), the GPU row says `n/a` and chat still works. See AMD GPUs for the AMD sources.

The block is a small table, right-aligned as a whole, with the same height on every screen:

```
Host                     RAM 11/720 GiB  CPU 1%
GPU1*  GeForce RTX 4090    2.9/24.0 GiB     12%  31°C  69W
GPU0   GeForce RTX 4090    0.0/24.0 GiB      0%  25°C  24W
                                                +6 more GPUs
```

Each GPU row has the name in the terminal's default text colour, VRAM used/total, utilization, temperature and power. VRAM is in GiB on cards with 10 GiB or more, otherwise in MiB. A model loaded on that GPU (`nvidia-smi` compute memory) makes the row bold and adds `*`; those GPUs come first. `STATUS_ROWS` (default 4, 1–16) caps the rows; the last one then counts the GPUs left out. The block never wraps: on narrower terminals the GPU name is shortened and then dropped, then power, temperature and load. The screen title is shortened before it can reach the block.

| | green | yellow | orange | red |
| --- | --- | --- | --- | --- |
| Temperature | < 50°C | 50–60 | 60–70 | ≥ 70 |
| Power | < 50W | 50–75 | 75–150 | ≥ 150 |
| VRAM used | < 25% | 25–50 | 50–75 | ≥ 75 |

The `Host` row comes first with two host figures: total CPU usage (`CPU 48%`, all cores together) and RAM used out of the total (`RAM 32/126 GiB`, used is total minus available). They come from `/proc/stat` and `/proc/meminfo`, which a container without memory limits reads from the host, so they cover the whole machine, including a model running on the CPU. Both use the VRAM colour bands. CPU shows `…` until the second sample. `SYS_STATS=off` hides the row; with `GPU_STATS=off` and `SYS_STATS=on` only the system figures are shown. On Docker Desktop the figures are for its VM.

`50–60` means 50 ≤ t < 60, and the same pattern for the other open ends. nvidia-smi temperature can be a fraction (`60.06`). The block rounds the number and colours the raw value.

The runtime image is Debian (glibc) so the NVIDIA toolkit can inject `nvidia-smi`. `utility` is statistics only. It does not take the GPU away from Docker Model Runner. After changing compose, recreate the container.

## Context

For mixed-model endpoints, set overrides under a backend's `models` map, keyed by the exact model ID in its listing. `context_window` supplies a fallback when a session or live backend has no more specific context size. `vision: false` disables image sends for that model. `vision: true` enables them, with the usual fallback after a server rejects images.

The text budget reserves up to 1,024 estimated tokens for the reply when the model's context window is known. Estimates exclude image token costs, which vary by backend. Press `ctrl+p` in chat to see the destination and current file text and image attachments. The preview reflects the current selection. The app builds the request from the latest selection when you send.


The chat title shows how much of the model's context the conversation uses: `ai/gpt-oss:20b · ctx 12.4k/32k 38% · GPU`. The size is the one chosen with the context picker, otherwise the size configured in DMR (`GET /engines/_configure`) or, on a `llamacpp` backend, the server's per-slot context (`GET /props`), otherwise `context_window`, otherwise the model's maximum from the model list, otherwise `?`. The count after each reply is the backend's own (`usage.prompt_tokens + completion_tokens`, or llama.cpp `timings`). A `~` marks an estimate (about four bytes per token) for text added since the last reply, or before the first one. From `CONTEXT_WARN_PCT` (80%) the gauge adds `⚠ ctrl+x`.

`ctrl+x` opens the context panel: size and where it comes from, tokens in use with a bar, the last reply (prompt, cached prompt, reply tokens, tokens per second) and an estimate per part (system prompt, files, chat, summary).

- `r` resets the chat history after a y/n confirm. Uploaded files and the edit workspace stay.
- `c` compresses. The model gets the older messages with `COMPRESS_PROMPT` and writes a summary. The last `COMPRESS_KEEP_TURNS` exchanges (2) stay as they are. The summary replaces the older messages, is shown in the chat as a note, and is sent with the system prompt from then on. Compressing again folds the previous summary in. `ctrl+c` cancels it.

Included files are sent with every message and are not compressed. Exclude files with `ctrl+f` to free context. When the backend refuses a request that no longer fits (llama.cpp `exceed_context_size_error`), the chat says so and points to `ctrl+x` and `ctrl+o`.

## Docker Hub models

`p` on the model list opens the Docker Hub screen. Type to search the `ai/` namespace (name and description, most pulled first), enter moves to the results, enter on a repository lists its tags with their download size; tags already pulled are marked `✓ pulled`. Only GGUF builds are listed unless `HUB_ALL_TAGS=on`.

Enter on a tag opens the space check before anything is downloaded:

```text
Pull ai/qwen3:8b-q8_0

  Download size        8.1 GiB
  Queued pulls         4.7 GiB
  Kept free            2 GiB
  Needed               14.8 GiB
  Free on model disk   50 GiB

Enough space.
y queues the pull · n cancels
```

The size is the tag's size on the Hub. Free space is read from the filesystem behind `MODEL_STORE_PATH` (the read-only mount of DMR's model store, so the disk where the model ends up). When the download, what queued pulls still need and `MODEL_PULL_MIN_FREE` do not fit, the pull is refused with the shortfall. Without `MODEL_STORE_PATH` the free space is unknown; the screen says so and `y` pulls anyway.

Only `y` queues the pull; enter does not, so a repeated enter cannot start a large download. It runs in the background through DMR's `POST /models/create`, keeps going when you leave the screen or disconnect, and the queue is shared: everyone sees all pulls with a progress bar, size, speed and who started them. `tab` reaches the downloads; `c` cancels your own pull. The model list shows how many pulls are running; refresh it with `r` once one is done. Pulls are open to every user who can log in. Set `MODEL_PULL=off` to hide them.

The container needs outbound HTTPS to `hub.docker.com` for the search. DMR downloads the model itself.

A cancelled or failed pull leaves its partial layer in DMR's store (`blobs/sha256/<digest>.incomplete` in the model volume). DMR keeps it so pulling the same model again resumes the download, and it deletes unfinished downloads older than 7 days when it starts. Until then the partial file counts against the free space shown here. To reclaim it sooner, pull the model again and remove it, or delete the `.incomplete` file from the volume while no pull is running.

## Markdown

Finished assistant replies are rendered as Markdown (headings, emphasis, lists, tables, links, and highlighted code) with a fixed dark style, wrapped to the chat width. The rendered text starts at the left edge, same as raw mode, so copying a block does not paste a margin in front of every line. Indentation that is part of the reply, such as nested YAML, is kept. The renderer does not query the terminal background, so it is safe over SSH. `MARKDOWN=off` leaves replies as plain text. `ctrl+r` switches the session. A reply that is still streaming stays plain text, then renders once it finishes. User messages and the collapsed thinking block stay plain. A wide table is wrapped, and any line that is still wider than the viewport is clipped.

## Reasoning

Reasoning stays collapsed. While the model is thinking, the transcript shows `▸ Thinking…` with a spinner and elapsed time. After the reply, it shows `▸ Thought for Ns`. `ctrl+t` expands or collapses the latest block. Each message keeps its own state. Expanded text is dimmed.

That covers `delta.reasoning` and `delta.reasoning_content` (models such as gpt-oss) and `<think>...</think>` tags inside the answer text (models such as Qwen), including a tag split across stream chunks. Reasoning is not sent back on the next turn. A null or non-string reasoning field is ignored.

## Shared GPU

Every SSH session shares one GPU. Warming or unloading takes a process-wide lock so two sessions do not load and unload at the same time. Chat requests themselves are not locked.

`ctrl+n` asks DMR to unload all runners, then returns to the model list. That affects every connected session. DMR will not unload a runner that is inside a request. A reply that is still streaming in another session keeps its runner until it finishes.

`ctrl+q` and a dropped connection remove the TUI session. Only if the count is now zero does the process call `POST /engines/unload` with `{"all":true}` in the background, with a 15s timeout and the same GPU lock. If another session connects while unload is waiting for the lock, the unload is skipped and that is logged.

`esc` on the chat screen stays connected. If this is the only TUI session it unloads, then returns to the welcome screen. If someone else is still in the app it skips the unload and still returns to welcome.

## Memory check

Before a model loads, the app estimates how much memory it needs and compares that with what is free right now (`nvidia-smi` `memory.free` per GPU, or free VRAM from `amd-smi`, `rocm-smi` or `/sys` on AMD, and `MemAvailable` for the CPU target). On an AMD APU the figure is VRAM + GTT and is labelled `shared`. If no GPU memory source works, the screen says so.

Estimate:

- Weights: the tensor data size from the GGUF header (all shards). The token embedding table stays in system RAM (llama.cpp never offloads it), so it counts only for the CPU target. A vision projector is added on the first GPU.
- KV cache: `2 × Σ layers (KV heads × head dim) × context × 2 bytes` (f16). Sliding-window layers (Gemma, gpt-oss) only keep the window plus one batch. Layers without attention (hybrid and recurrent models) keep none.
- Recurrent state for hybrid models (linear-attention / SSM layers), from the `ssm.*` header keys, for each of DMR's 4 parallel slots.
- Compute buffer and a per-GPU runtime overhead of about 256 MiB.
- Plus 3 % for error. Measured against real loads, estimates land roughly 2–5 % above actual GPU usage.

Placement:

- Auto spreads layers over every GPU in proportion to free memory, which is llama.cpp's default. Each GPU must fit its own share, its compute buffer and the headroom. Enough memory in total is not enough.
- A single GPU sends `--device CUDA<n>` (`ROCm<n>` for AMD, or the `GPU_DEVICE_PREFIX` you set). CPU sends `--device none`, so nothing is offloaded.
- Changing the settings of a model that is loaded and idle makes DMR stop its runner before starting the new one. The memory that runner holds (as estimated, capped at what the GPU reports in use) counts as free for that check, so the model does not compete with itself.
- Headroom is `max(FIT_MARGIN_MIB, FIT_MARGIN_PCT % of the device)`. Using part of it is reported as tight and still allowed. Exceeding free memory is refused.

Where the numbers come from:

1. GGUF headers from a read-only mount of DMR's model store (`MODEL_STORE_PATH`). Only the first megabytes of each model file are read.
2. Without the mount, GPU memory measured after an earlier successful load of the same model, context and target (`FIT_USAGE_PATH`).
3. With neither, the size is unknown. The check says so and loads only after `y`, or never with `FIT_CHECK=strict`.

DMR does not report model sizes or GGUF metadata over its API (v1.2.9), so the mount is what makes the check exact. On Docker Engine, DMR keeps models in the volume `docker-model-runner-models`. Compose mounts it read-only:

```yaml
    environment:
      MODEL_STORE_PATH: /dmr-models
    volumes:
      - dmr-models:/dmr-models:ro

volumes:
  dmr-models:
    external: true
    name: docker-model-runner-models
```

Check the name with `docker volume ls`. If DMR does not keep models in a Docker volume (Docker Desktop, for example), remove the mount, the volume entry and `MODEL_STORE_PATH`. The check then relies on measured usage. The mount is read-only and contains only model files. It gives no access to Docker.

Settings go to DMR as `POST /engines/_configure`, the same API as `docker model configure`. The check screen shows the equivalent command, for example:

```bash
docker model configure --context-size 32768 ai/gpt-oss:20b -- --device none
```

DMR keeps one configuration per model for all sessions, and forgets it when it restarts. The app sends it again before every load. If another session is in the middle of a reply on the same model, DMR refuses the change (HTTP 409), and the app says so instead of loading.

The estimate is an estimate. Another process can take GPU memory between the check and the load, and some architectures allocate more than the formula expects. The headroom absorbs small errors.

## DMR HTTP API

Written against DMR v1.2.9, whose routes use the prefix `/engines`. Reference: [DMR REST API](https://docs.docker.com/ai/model-runner/api-reference/). Some third-party pages still say `/inference/unload`. That path does not match v1.2.9.

| What | Request |
| --- | --- |
| List pulled models | `GET /engines/v1/models` |
| Warm into GPU memory | `POST /engines/v1/chat/completions` with header `X-Preload-Only: true` and body `{"model":"<full id>","messages":[]}` |
| Stream a reply | `POST /engines/v1/chat/completions` with `"stream": true` |
| Unload all runners | `POST /engines/unload` with `{"all":true}` |
| Set context size and runtime flags | `POST /engines/_configure` with `{"model":"<full id>","context-size":32768,"runtime-flags":["--device","CUDA1"]}`. 202 on success, 409 when the model is busy |
| Read configurations | `GET /engines/_configure?model=<full id>` |
| Running runners | `GET /engines/ps` |

`POST /models/load` imports a model tar in v1.2.9. This app does not call it.

A model list entry looks like `docker.io/ai/gpt-oss:20b` with an empty `dmr` object. The list does not report vision support. An empty `data` array means no models are pulled.

## Security

- `AUTH_MODE=open` belongs on a trusted LAN. Do not publish port 2222 on the public internet in open mode. Use `AUTH_MODE=keys` beyond that LAN.
- No Docker socket, no `docker` CLI, and no shell in the session. Context size and GPU/CPU placement use DMR's HTTP API, whose runtime flags DMR checks against its own allowlist.
- The optional model store mount is read-only. The app only reads GGUF headers and the store index from it, and its free space for the pull check.
- Model pulls (`p`, on by default for every user) go through DMR's HTTP API, not the Docker socket. The Hub is read anonymously over HTTPS. Anyone who can log in can fill the model disk up to `MODEL_PULL_MIN_FREE`; set `MODEL_PULL=off` where that is not wanted.
- Chat text is sent only to the backend the session is bound to: an admin backend, or a custom URL the user added and confirmed. The server log records connections, backend names and model ids, and the host of an added custom URL, not message bodies.
- Custom URLs are off by default. When on, every connection to one is checked against `backend_policy` at connect time; link-local and metadata addresses are never reachable. See Backend screen and custom URLs.
- The image runs as non-root (uid 65532), read-only, with all capabilities dropped and `no-new-privileges`.
- Do not commit host keys or `authorized_keys`.
- Model-proposed edits never touch the uploaded files and are never run. They are applied only after review, and only to text files inside the user's upload paths.

## Limitations

- Unload skips runners that are mid-request. `ctrl+n` cannot free the GPU out from under another session's in-flight reply.
- Cancelling a warm (by leaving the session) aborts the HTTP wait. DMR may still finish loading the runner it already started.
- Concurrent chats share whatever is currently loaded.
- Edits are exchanged as text blocks, not tool calls. A model that does not follow the format produces no proposal. `WHOLE` rewrites need the file shown in full, so a file cut by the token budget can only get `SEARCH`/`REPLACE` edits.
- Edits and exports belong to the TUI session. Several TUI sessions with the same username share one workspace and one `downloads/` folder.
- Model deletion and runner installation are host operations. DMR pulls use the Hub queue. The app configures context size and placement per model, but it does not reinstall the runner (`docker model reinstall-runner --gpu`). Switching the whole runner between CUDA and CPU images needs the Docker API, so it stays a host task.
- GPU indexes in the target picker follow `nvidia-smi` (or amd-smi, or the card order in `/sys`, on AMD). llama.cpp names devices in its own order (`CUDA0`, `CUDA1`, or `ROCm0`, `ROCm1`). On hosts with different GPU models the two orders can differ unless DMR runs with `CUDA_DEVICE_ORDER=PCI_BUS_ID`.

## Develop

```bash
go test ./...
go vet ./...
go test -race ./...
docker build -t ssh-llm-tui:1.5.1 .
```

Go 1.24 or newer. The module downloads a newer toolchain if the system Go is older.
