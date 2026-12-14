#!/usr/bin/env bash
# Runs the osbox sandbox suite on Linux (bubblewrap) in a container, as an
# ordinary user and as root. Docker's default seccomp and AppArmor profiles
# forbid the user namespaces bubblewrap makes, so they are lifted for the
# container; the suite then proves what the sandbox itself enforces.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
repo=$(cd "$here/../.." && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
arch=$(docker version --format '{{.Server.Arch}}')
docker build -q -t osbox-test:local "$here" >/dev/null
(cd "$repo" && CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$out/osbox.test" ./feature/sandbox/osbox/)
rc=0
for uid in 1500 0; do
  if docker run --rm --security-opt seccomp=unconfined --security-opt apparmor=unconfined --security-opt systempaths=unconfined \
      --user "$uid" -e OSBOX_INTEGRATION=1 -v "$out/osbox.test:/t/osbox.test:ro" osbox-test:local /t/osbox.test -test.v >"$out/uid$uid.log" 2>&1; then
    echo "uid $uid: PASS ($(grep -c -- '--- PASS' "$out/uid$uid.log") passed, $(grep -c -- '--- SKIP' "$out/uid$uid.log" || true) skipped)"
  else
    rc=1
    echo "uid $uid: FAIL"
    grep -A8 -- '--- FAIL' "$out/uid$uid.log" | head -40
  fi
done
exit $rc
