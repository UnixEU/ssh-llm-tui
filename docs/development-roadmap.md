# Local backend development roadmap

The SSH terminal should give users a predictable workflow across Docker Model Runner (DMR), vLLM, Ollama, llama.cpp server, and other OpenAI-compatible servers. The goals below define the changes and the checks to run before merging.

## 1. First-class local backends

- Provide copyable configurations for DMR, vLLM, Ollama, and llama.cpp server. Show how to reach each backend from a native build and from Compose. Document model IDs, authentication options, and which actions the TUI exposes.
- Cover both llama.cpp single-model and router modes. Verify that router load and unload actions respect the lifecycle configuration and that single-model mode presents the actions it supports.
- Use the existing OpenAI-compatible adapter for vLLM and Ollama where it covers the workflow. Consider provider-specific code when it enables a concrete feature, such as Ollama model lifecycle controls.
- Add a capability matrix for model discovery, streaming chat, reasoning, usage, vision, load and unload, and pulls. Use provider-shaped fixtures for discovery, streaming, cancellation, and image rejection. Keep the generic OpenAI-compatible configuration supported.

## 2. Shared-server identity and permissions

- Map authorized SSH keys to stable account identities. Use the same identity for workspace state, uploads, downloads, SCP, and SFTP. Define how existing username-based workspaces are migrated or explicitly assigned.
- Preserve trusted personal open-mode use. Document the identity and sharing behavior in each mode.
- Add configurable per-account generation limits and permissions for shared operations such as model pulls and unloads.
- Verify that separate accounts have isolated workspaces, multiple keys assigned to one account can share its workspace, and limits remain correct across disconnects.

## 3. Bound upload processing

- Check source image dimensions and pixel count before decoding. Cap document extraction work and output. Limit concurrent image and document processing.
- Verify that ordinary images, PDFs, and DOCX uploads still work. Check that files outside the configured limits produce clear errors and that subsequent uploads still succeed.

## 4. Handle incomplete replies

- Recognize completion events and supported finish reasons. When the stream closes early, preserve the partial reply and show that the response was interrupted.
- Cover explicit completion, valid finish followed by EOF, early EOF, and user cancellation across the shared streaming adapter.

## 5. Improve model context and attachment controls

- Add per-model context window and vision overrides for endpoints serving multiple models. Reserve space for the reply when budgeting context and label estimated counts.
- Show the destination backend and which files and images will be included before sending. Verify the preview reflects the request after switching backends and after changing file selection.
- Check mixed text and vision models, differing model context windows, and near-limit prompts.

## 6. Keep verification and documentation current

- Run the documented Go build, tests, vet, and race suite in CI. Include provider fixtures in the default suite and document live checks separately.
- Reconcile the README statements about model pulls with the DMR pull queue and the permission settings.
- Before merging, run the SSH workflow against DMR, vLLM, Ollama, and both llama.cpp modes where available. Record the server versions and models used, actions checked, and any unverified configurations.
