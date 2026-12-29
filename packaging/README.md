# Packaging notes

## Linux systemd

Install the single binary and the unit file, create the config/data/log
directories, then create an Owner before starting:

```bash
install -Dm755 dist/paneld-linux-amd64 /usr/local/bin/paneld
install -Dm644 packaging/systemd/nexpanel.service /etc/systemd/system/nexpanel.service
mkdir -p /etc/nexpanel /var/lib/nexpanel /var/log/nexpanel
chmod 700 /var/lib/nexpanel /var/log/nexpanel
paneld --create-user admin --password-file /root/nppw
systemctl daemon-reload
systemctl enable --now nexpanel
```

The config defaults to `/etc/nexpanel/paneld.json`, `/var/lib/nexpanel` and
`/var/log/nexpanel`. A non-loopback listener must have `tls_cert` and
`tls_key` configured. `PrivateTmp` is safe because downloads and plugin
staging use the data directory.

The core does not yet self-install as a Windows Service; run it in the
foreground or wrap it with an existing service manager until the native
Service Control Manager adapter is implemented. This is tracked as a known
limitation in the README.
