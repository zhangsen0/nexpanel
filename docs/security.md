# NexPanel Security Model

The core may run as root or Administrator. Security is enforced by the core,
not by trusting plugins, browser pages, or transport alone.

## Default deployment

* The core binary's built-in default listener is `127.0.0.1:7800`.
* The official one-command installer defaults to an **external HTTPS listener**
  on `0.0.0.0:7800`: it generates a per-install self-signed certificate with
  the public IP (when detectable) in the SAN list, and enables HTTPS on
  systemd/OpenRC. Operators who want local-only access can set
  `NEXPANEL_LOOPBACK_ONLY=1`.
* A non-loopback listener without `tls_cert`/`tls_key` is rejected at startup;
  plaintext remote management is never served.
* TLS minimum is 1.2; certificate verification is never disabled anywhere.
  A self-signed install certificate protects transport and is suitable for
  bootstrap/testing, but production deployments should install a trusted
  certificate (`NEXPANEL_TLS_CERT`/`NEXPANEL_TLS_KEY` or config files).
* No default account/password exists. The first Owner is created through the
  CLI or a one-time bootstrap token.
* Login cookies are `HttpOnly`, `SameSite=Strict`, and `Secure` when TLS is in
  use. CSRF tokens are required on all authenticated unsafe HTTP methods.
* Login failures are rate limited per source/username; sessions expire after
  idle and absolute timeouts. Role/disable changes revoke sessions.
* Passwords use PBKDF2-HMAC-SHA256 (210k iterations by default) with random
  salts. TOTP verification is implemented for users that have a secret.
* Default CORS is disabled; only explicitly configured origins receive CORS
  headers.

## Authentication and authorization

Fixed roles: Owner, Admin, Operator, Auditor, ReadOnly. Owners have all
capabilities; Admin cannot manage users or apply core updates; all other
roles are restricted to explicit capability sets. Users may receive extra
capabilities. Never rely on hidden UI: every plugin host operation checks the
user's current capability map and the plugin's administrator-approved
capability set.

Plugin manifests declare capabilities, not grants. Market installation
requires approval of each capability that is not already granted to an
installed version. Approval is audited. There are no embedded production
plugin implementations: even official `core.*` plugins are signed market
packages. During setup/first start the core automatically installs missing
official core plugins at their latest stable version from the trusted official
market and auto-approves only the capabilities declared in the verified signed
manifests; this bootstrap is one-time per plugin ID and audited with the
synthetic user `system:preinstall`. The `core.` namespace is accepted only from
the trusted official market source; a third-party market cannot supply
`core.*` IDs. The signed core binary provides the plugin runtime, capability
broker and system primitives, not plugin business logic. Administrator-initiated
third-party installation still requires explicit capability approval.

## Plugin capability providers

Provider plugins declare `provides` capabilities with an explicit operation
whitelist and consume low-level core primitives. A consumer must declare the
provided capability in both `capabilities` and `requires`; less than one
active provider per capability is not allowed, and provider removal/disable is
blocked while another plugin requires it. The user's permission is checked for
the provided capability and the consumer plugin's approval is checked before
routing. Provider-internal Host API calls run with the provider's approved
capability set as service authority and retain the original user for audit;
they do not inherit extra user permissions. File operations through a
provider keep the consumer's approved filesystem roots, so a provider cannot
widen the caller's path scope.

Installing or enabling a provider plugin is a privileged operation. The
official providers are signed official-market plugins installed by an
administrator, not embedded in the core; third-party providers must be
explicitly trusted and are subject to the same manifest, signature, approval
and audit checks.

## Plugin sandbox

Plugins are NVM bytecode executed by an in-process interpreter:

* no FFI, native libraries, sockets, processes, filesystem syscalls, threads,
  environment reads or host pointers;
* fuel, stack depth, memory, call depth, wall-clock timeout and output limits
  are enforced per call;
* a VM panic or runtime error fails only that call;
* every `panel.*` host call rechecks identity, capability approvals, user
  rights and arguments.

Plugin UI is served in `sandbox="allow-scripts"` iframes without
`allow-same-origin`, `allow-top-navigation`, `allow-popups` or download
permissions. The iframe never receives session cookies or CSRF tokens. A
per-frame random nonce is delivered by `postMessage`; the Shell validates the
iframe `contentWindow`, plugin id, nonce, method shape and argument size, then
performs the authenticated API call itself. CSP limits plugin pages to inline
code and their own `ui/`/`assets/` plus the Shell's `/static/plugin-bridge.js`.

## Filesystem

All host paths are made absolute, cleaned, and resolved against approved
roots. Symlinks are resolved for existing paths and the nearest existing
ancestor for new paths. The resolved path must stay inside an approved root.
Third-party plugins have no filesystem roots by default. The installed
`core.file-manager` plugin defaults to `/` on Linux (or `C:\` on Windows) and
can be restricted with `file_roots`. Capabilities also require a user role
that grants them.
Writes are bounded, use temporary files + fsync + rename and never accept
setuid/setgid mode bits.

`filesystem.transfer` issues short-lived HMAC-signed bearer URLs on
`/api/v1/transfers/{token}`. Download/upload tokens are bound to an already
authorized path, plugin, user, direction, expiry and size limit; upload tokens
are one-time and uploads are streamed with size enforcement. Token URLs are
redacted from access logs and are served without session cookies.

## Downloads and markets

Downloads are HTTPS-only, streamed to disk, size-bounded and hashed while
streaming. Each redirect is revalidated for scheme, host allowlist, DNS/IP and
redirect count. Loopback, RFC1918, link-local, CGNAT, ULA, metadata and other
special addresses are rejected unless an administrator explicitly puts a host
in `trusted_hosts`. TLS verification cannot be disabled. Environment proxy
variables are ignored; proxy prefixes and an optional explicit HTTP CONNECT
proxy are configured only by the administrator.

Market index and plugin records are signed over canonical JSON. Package
signatures cover `{"id","version","sha256"}`. Installed artifacts must match
the signed record's id, version, size and SHA-256, and the package manifest
must match the record. Invalid signatures or hashes never fall back to
installation.

## Updates

Update metadata and artifacts are signed. The staged binary is executed with
`--self-test` before replacement. The previous binary is retained under
`updates/rollback/`; failed replacement or state persistence restores it.
Concurrent update operations return `CONFLICT`. After replacement the running
process remains on the old code until restarted by the service manager.

## Storage and logs

The embedded WAL/snapshot store validates sequence numbers and CRCs. A
truncated final record is recovered; checksum corruption in the middle enters
read-only mode instead of silently discarding data. Passwords, tokens,
cookies, Authorization headers, private keys and sensitive file contents are
redacted from logs and audit records. Audit parameters also redact common
sensitive keys.

Audit redaction is recursive for nested maps/lists and covers credentials,
tokens, secrets, file content, SQL/query text, DSNs and connection strings.

## Known limitations

* Network/firewall apply uses a snapshot plus automatic rollback timer and
  explicit confirm/rollback operations; there is no built-in connectivity
  probe or graphical confirmation page in the core.
* The Windows adapter is implemented and cross-compiled, with Wine-based
  integration tests for its Win32 paths; a real Windows Server host is still
  required for full integration testing of Windows Service installation and
  Windows-native scheduler/firewall/package-manager paths.
* Provider plugins are privileged by design. Review `provides`, the low-level
  `capabilities` they request, and their source/signature before installing a
  third-party provider.
* Plugin UI policy relies on CSP and iframe sandboxing; audit reviews should
  inspect plugin UI assets before approving a plugin.
* The repository's example signing key is for this delivery only. Production
  deployments must rotate the trust key and keep the private key offline.
