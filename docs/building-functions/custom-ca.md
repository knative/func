# Building Behind a TLS-Intercepting Proxy (Custom CA)

Some networks send all HTTPS traffic through a proxy that re-signs it with a
corporate CA. A build then fails to download its dependencies with errors like
`x509: certificate signed by unknown authority`, because the build container
does not trust that CA.

`--build-cafile` makes the build trust it:

```
func build --build-cafile ~/corp-ca.pem
```

The file is a PEM file with one or more CA certificates. A relative path is
resolved against the function directory. The certificates are used at build
time only and are not added to the function image.

Keep the CA file outside the function directory if you can. A file inside it
is part of the function's source: it is copied into the image with the rest of
the source and may end up committed with it. If it has to live there, list it
in the function's `.funcignore` (and `.gitignore`), for example:

```
# .funcignore
corp-ca.pem
```

The build still trusts it, as `--build-cafile` reads the file directly and not
from the source.

The flag is supported by `func build`, `func deploy` and `func run`, with the
pack builder only. It can also be set with `FUNC_BUILD_CAFILE`.

## Where the setting is kept

The path describes your machine, not the function, so it is remembered in the
function's local settings, `.func/local.yaml`, and not in `func.yaml`. The
`.func` directory is not committed, so other copies of the function (a
colleague's checkout, CI, an on-cluster rebuild) are not affected.

Builds that do not support it ignore the remembered value, and also
`FUNC_BUILD_CAFILE`, so you can export it in your shell profile for all your
functions: a later `func deploy --remote` or a build with another builder
works as usual. Passing a file with `--build-cafile` on such a command is an
error.

To stop using it, pass an empty value once, with any builder:
`func build --build-cafile=`.

## How it works

The certificates are given to the build as a service binding of type
`ca-certificates`, mounted read-only at
`/platform/bindings/func-build-ca` (or under `$SERVICE_BINDING_ROOT` when you
set it as a build env). The
[Paketo CA Certificates buildpack](https://github.com/paketo-buildpacks/ca-certificates)
adds them to the trust store of the build, one certificate per file
(`ca-0.pem`, `ca-1.pem`, ...). The files are readable by the build user
whatever your umask is. On Linux hosts with SELinux (e.g. Podman on
Fedora/RHEL) the binding is also relabeled so the build can read it.

Some clients read only their own CA bundle and not that trust store:
Poetry, which installs Python dependencies, and git. For them, func also
mounts a bundle of the public root certificates (the ones func adds to the
images it builds with the host builder) followed by your certificates, at
`/platform/bindings/func-build-ca-bundle/ca-certificates.crt` (or under
`$SERVICE_BINDING_ROOT`), and points
these build envs at it, for that build only:

- `REQUESTS_CA_BUNDLE`, read by Poetry and pip
- `GIT_SSL_CAINFO`, read by git

Since the bundle keeps the public roots, this works both behind a
TLS-intercepting proxy and with a CA for a single private server: downloads
from public hosts keep working. Nothing is written to `func.yaml`, so a build
without `--build-cafile` is not affected.

If you set one of these variables in the function's build envs yourself, your
value is used instead.

## Runtimes

Checked with the default builders behind a TLS-intercepting proxy:

| Runtime | Works with `--build-cafile` alone |
|---|---|
| Go, Node.js, TypeScript, Python, Quarkus, Spring Boot | yes |
| Rust | no, see below |

Dependencies fetched with git, such as Go modules from a VCS
(`GOPROXY=direct`, private modules), work too.

### Rust

The Rust buildpacks of the default builder do not include the CA Certificates
buildpack, so the certificate is not applied and the build cannot download its
toolchain. There is no workaround yet.
