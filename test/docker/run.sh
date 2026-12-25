#!/usr/bin/env bash
# Checks the image the way the documentation runs it: without privileges, on a read-only
# system. It needs Docker, curl and python3.
#
#   test/docker/run.sh <image>
set -euo pipefail

IMAGE=${1:?usage: run.sh <image>}
NAME=bealerted-image-test
# shellcheck source=test/lib.sh
. "$(dirname "$0")/../lib.sh"
logs() { docker logs "$NAME"; }
trap 'docker rm -f "$NAME" >/dev/null 2>&1 || true; docker volume rm "$NAME" >/dev/null 2>&1 || true; kill "${RECEIVER:-}" 2>/dev/null || true; rm -rf "$WORK"' EXIT

step "Image"
version=$(docker run --rm "$IMAGE" --version)
[ "$version" = "bealerted $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$IMAGE")" ] || fail "the version is $version"
[ "$(docker run --rm --entrypoint ba-tool "$IMAGE" --version)" = "ba-tool ${version#* }" ] || fail "ba-tool has another version"
user=$(docker image inspect --format '{{.Config.User}}' "$IMAGE")
[ "$user" = 65532:65532 ] || fail "the user is $user"

step "Start"
mkdir "$WORK/config"
chmod 0755 "$WORK" "$WORK/config"
configuration before >"$WORK/config/bealerted.yml"
chmod 0644 "$WORK/config/bealerted.yml"
docker run --rm -v "$WORK/config:/etc/bealerted:ro" --entrypoint ba-tool "$IMAGE" check --config /etc/bealerted/bealerted.yml
receiver
docker run -d --name "$NAME" --network host --read-only --cap-drop ALL --security-opt no-new-privileges \
	-v "$WORK/config:/etc/bealerted:ro" -v "$NAME:/var/lib/bealerted" \
	"$IMAGE" run --config /etc/bealerted/bealerted.yml >/dev/null
wait_for "healthy" healthy
silence
send A Muted
wait_for "notification" notified A

step "Restart"
docker restart -t 60 "$NAME" >/dev/null
wait_for "healthy" healthy
wait_for "the silence remains" silenced
sleep 2
notifications 1

step "Reload"
configuration after >"$WORK/config/new"
chmod 0644 "$WORK/config/new"
mv "$WORK/config/new" "$WORK/config/bealerted.yml"
docker kill -s HUP "$NAME" >/dev/null
wait_for "new configuration" reloaded after

step "Stop"
docker stop -t 60 "$NAME" >/dev/null
code=$(docker inspect --format '{{.State.ExitCode}}' "$NAME")
[ "$code" = 0 ] || fail "exit code $code"
echo "ok: the image works"
