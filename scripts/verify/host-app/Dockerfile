# A host of a host pack for scripts/verify/host-app-check.sh: Ubuntu 24.04 with systemd as
# the first process, and the tools of the stand-ins of the check.
FROM ubuntu:24.04@sha256:168a88cc61bdd95c8f871e3903d4e0a525e340c2b28a70dadd6d1503ecc7c391

RUN apt-get update && \
  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
  ca-certificates curl e2fsprogs iproute2 iptables openssl python3 systemd systemd-sysv \
  util-linux && \
  rm -rf /var/lib/apt/lists/*

STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
