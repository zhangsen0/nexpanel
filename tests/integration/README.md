# Linux/Virtual-Machine integration

The 0.1.0 delivery ran a scripted test against a user-provided CentOS Stream 9
x86_64 VM as root with a temporary data directory. It verified:

- authentication, CSRF, RBAC, audit;
- Linux identity/metrics/capability detection;
- file manager round trips, path-root confinement and symlink escapes;
- process listing and TERM signal;
- systemd service list/start/stop with a temporary unit;
- builtin plugin disable/enable and uninstall protection;
- market refresh/catalog/install/invoke/uninstall and update metadata
  signature verification;
- sandboxed iframe CSP and the Shell bridge asset.

A reproducible external test should:

1. Build `paneld-linux-amd64` and copy it to the test VM.
2. Run `paneld --self-test`.
3. Start with a loopback-only config and a temporary data directory.
4. Create an Owner with `--create-user` and a password file (delete the file
   afterward).
5. Drive the HTTP API with an authenticated cookie jar and CSRF token.
6. Clean up any temporary service unit, users, files and test scripts.

Do not run service sign/start/stop checks on a production host.
