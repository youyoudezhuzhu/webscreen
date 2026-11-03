# scrcpy-server patch: root secure capture (experimental)

`root-secure-capture.patch` is applied to the **pinned upstream scrcpy v5.0.1**
server source before building the embedded `scrcpy-server-v5.0.1`.

- Mechanism, evidence and limitations: [`doc/root-capture-feasibility.md`](../../../doc/root-capture-feasibility.md)
- Rebuild: `./scripts/build-scrcpy-server.sh` (needs `ANDROID_HOME` with
  `platforms;android-36` + `build-tools;36.0.0`)
- Output: `sdriver/scrcpy/bin/scrcpy-server-v5.0.1` (embedded via `//go:embed`)

The patch adds one server option, `secure_capture=true`, which creates a
`VIRTUAL_DISPLAY_FLAG_SECURE` mirror virtual display through
`DisplayManagerGlobal.createVirtualDisplay`. It only has an effect when the
server runs as **uid 1000 (AID_SYSTEM)**; that requirement comes from
`DisplayManagerService` and is not negotiable (root uid 0 is rejected).

Without the option the server behaves exactly like upstream scrcpy 5.0.1, so
the standard capture path is unaffected.

License: scrcpy server is Apache-2.0 (see `../bin/LICENSE`); this patch is part
of WebScreen and licensed under AGPL-3.0 like the rest of the project.
