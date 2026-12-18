FROM harbor.durp.info/dockerhub/library/python:3.12-alpine@sha256:3ed2b2d6f92e4b4fce1ae0ea0e6759f05799626387ec288962e947565ab7d3dc

# Test-only execution image and disposable SSH target. No image publication.
RUN apk add --no-cache \
    libedit=20260512.3.1-r0 \
    openssh-client-common=10.6_p2-r0 \
    openssh-client-default=10.6_p2-r0 \
    openssh-keygen=10.6_p2-r0 \
    openssh-server-common=10.6_p2-r0 \
    openssh-server=10.6_p2-r0 \
    openssh-sftp-server=10.6_p2-r0 \
    openssh=10.6_p2-r0
COPY requirements.txt THIRD_PARTY_NOTICES.txt /opt/ansible-notices/
RUN python -m pip install --no-cache-dir --require-hashes --only-binary=:all: \
    -r /opt/ansible-notices/requirements.txt
LABEL org.opencontainers.image.licenses="GPL-3.0-or-later AND Python-2.0 AND BSD-2-Clause AND BSD-3-Clause AND Apache-2.0 AND MIT AND MIT-0 AND ISC AND SSH-OpenSSH"
USER 65534:65534
