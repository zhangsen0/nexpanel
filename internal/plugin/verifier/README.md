# plugin/verifier

Pre-activation validation of an extracted plugin directory.

## API

- `VerifyDir(dir string, opts Options) (*Result, error)`
- `Options{CoreVersion, Platform, KnownCapabilities, ManifestPath, ModulePath,
  RequireFileList, MaxFiles}` (`plugin.json` / `module.nvm` defaults).
- `Result{Dir, Manifest, Module, Files, Exports, TotalBytes, FileListVerified}`
- `FileList{SchemaVersion, Files[]{Path, SizeBytes, SHA256}}` for optional
  `files.json`.

## Checks

1. Directory exists and is a real directory (not a symlink).
2. Package walk rejects symlinks/special files, >10000 files, >128 MiB per
   file, >512 MiB total; rejects script/executable extensions and ELF/PE/
   Mach-O executable magic.
3. `plugin.json` decoded with `manifest.Validate` (unknown fields rejected),
   including CoreVersion, Platform and KnownCapabilities.
4. `module.nvm` read within `nvm.MaxModuleBytes`, decoded and validated with
   `nvm.Decode`/`nvm.Validate`.
5. Every `manifest.Entrypoints` function must exist in `module.Exports`.
6. If `ui` is declared, `ui.entry` must exist as a regular file inside the
   package. Routes are page ids rendered by the entry UI, not file paths, so
   no per-route file is required.
7. If `files.json` exists, schema version 1, unique safe paths, every listed
   file must exist with matching size and SHA-256, and every regular file
   except `files.json` must be listed. `RequireFileList` makes it mandatory.

Failures are `*errs.Error` with `PLUGIN_INVALID`, or `PLUGIN_INCOMPATIBLE`
when the only manifest issues are core-version or platform incompatibility.

## Tests

`go test ./internal/plugin/verifier/` covers valid extraction (with/without
UI), missing/corrupt module, bad/unknown-field manifest, unknown entrypoint,
missing UI, forbidden extensions/magic/symlinks, compatibility codes, unknown
capabilities, files.json success/tamper/extra/missing/self-listing/required,
and invalid directory arguments.
