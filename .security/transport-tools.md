# Transport verification tools

The scanner image uses Debian Trixie Slim.
Its manifest digest is `sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979`.
The build copies the pinned Alpine CA bundle to start HTTPS package downloads.
APT uses Debian's HTTPS repositories and verifies the indexes with Debian's archive keyring.
The build installs Debian's `ca-certificates` package.
It installs Debian's `chromium-headless-shell` and `chromium-common` at version `156.0.8078.159-1~deb13u1`.
The packages come from the Debian Security repository.
Renovate updates both package pins in the same merge request.
The image retains package license notices under `/usr/share/doc`.
The Chromium packages retain their notices under `/usr/share/doc/chromium-headless-shell` and `/usr/share/doc/chromium-common`.

testssl.sh 3.2.4 uses GPL version 2.
Its exact source commit is `97763a411c525720a5f9bd9d2cded416b10f210a`.
The source archive SHA-256 is `6c33f1386f8d8a1cf2f6332a18e183fda8209974775d574e41dab01682cf04eb`.
The image retains the complete source and LICENSE under `/opt/testssl`.
The build removes bundled executable files.
The scanner uses the existing distribution OpenSSL executable.
The image adds Debian Trixie `busybox-static=1:1.37.0-6+b9`.
It supplies the required `hexdump` and `nslookup` commands under GPL-2.0.
Its notices remain in `/usr/share/doc/busybox-static/copyright`.
The scanner uses `ps` from `procps=2:4.0.4-9`.
The procps notice remains in `/usr/share/doc/procps/copyright`.
APT can update dependencies required by the requested packages.
No host tools are installed.

The fixture uses Caddy 2.11.7 under Apache-2.0.
Its manifest digest is `sha256:eb4d35b7452d1ab6171fbdbe8d9275b2301dad6dad92115d91e19fb9b24d510f`.
The development and demo launchers (`dev_stack.sh`, `dev_https_proxy.sh`, and `demo.sh`) use the same digest; `compose.yml` and `compose.example.yml` separately pin `sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0`.

The maintainer approved a Go TCP probe instead of Nmap for issue #50.
Debian Nmap 7.95+dfsg-3 still includes NPSL 0.95 in its source LICENSE.
Its packaging copyright summary does not remove these terms.
The project does not add or redistribute Nmap.
The replacement probe uses only the Go standard library.

Sources:

- https://github.com/testssl/testssl.sh/tree/97763a411c525720a5f9bd9d2cded416b10f210a
- https://packages.debian.org/trixie/chromium-headless-shell
- https://packages.debian.org/trixie/busybox-static
- https://packages.debian.org/trixie/procps
- https://github.com/caddyserver/caddy/tree/v2.11.7
- https://sources.debian.org/src/nmap/7.95%2Bdfsg-3/LICENSE
