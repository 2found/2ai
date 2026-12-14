# A Linux host for the osbox integration suite: bubblewrap, the toolchains
# the escape matrix runs, util-linux for shared local-server namespaces, and
# an ordinary user whose home holds a "key" a command must not read.
FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends bubblewrap python3 nodejs git curl ca-certificates util-linux procps ripgrep && rm -rf /var/lib/apt/lists/*
ENV TMPDIR=/tmp
RUN useradd -m -u 1500 -s /bin/bash runner && mkdir -p /home/runner/.ssh && echo key > /home/runner/.ssh/id_rsa && chown -R runner /home/runner
