#!/usr/bin/env bash
# Checks the images the way the documentation runs them: without privileges, on a read-only
# system. It needs Docker, curl and python3.
#
#   test/docker/run.sh <image of bealerted> <image of ba-dashboard> <image of ba-display>
set -euo pipefail

IMAGE=${1:?usage: run.sh <bealerted> <ba-dashboard> <ba-display>}
DASHBOARD_IMAGE=${2:?usage: run.sh <bealerted> <ba-dashboard> <ba-display>}
DISPLAY_IMAGE=${3:?usage: run.sh <bealerted> <ba-dashboard> <ba-display>}
NAME=bealerted-image-test
DASHBOARD_NAME=ba-dashboard-image-test
DISPLAY_NAME=ba-display-image-test
# shellcheck source=test/lib.sh
. "$(dirname "$0")/../lib.sh"
logs() { docker logs "$NAME"; docker logs "$DASHBOARD_NAME"; docker logs "$DISPLAY_NAME"; }
trap 'docker rm -f "$NAME" "$DASHBOARD_NAME" "$DISPLAY_NAME" >/dev/null 2>&1 || true; docker volume rm "$NAME" >/dev/null 2>&1 || true; kill "${RECEIVER:-}" 2>/dev/null || true; rm -rf "$WORK"' EXIT

step "Image"
version=$(docker run --rm "$IMAGE" --version)
[ "$version" = "bealerted $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}}' "$IMAGE")" ] || fail "the version is $version"
[ "$(docker run --rm --entrypoint ba-tool "$IMAGE" --version)" = "ba-tool ${version#* }" ] || fail "ba-tool has another version"
user=$(docker image inspect --format '{{.Config.User}}' "$IMAGE")
[ "$user" = 65532:65532 ] || fail "the user is $user"
for name in "$DASHBOARD_IMAGE" "$DISPLAY_IMAGE"; do
	title=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.title"}}' "$name")
	[ "$(docker run --rm "$name" --version)" = "$title ${version#* }" ] || fail "$name has another version"
	[ "$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.version"}} {{.Config.User}}' "$name")" = "${version#* } 65532:65532" ] || fail "wrong version or user of $name"
done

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

step "ba-dashboard"
mkdir "$WORK/dashboard"
chmod 0755 "$WORK/dashboard"
dashboard_configuration here "http://127.0.0.1:18880" >"$WORK/dashboard/ba-dashboard.yml"
chmod 0644 "$WORK/dashboard/ba-dashboard.yml"
docker run -d --name "$DASHBOARD_NAME" --network host --read-only --cap-drop ALL --security-opt no-new-privileges \
	-v "$WORK/dashboard:/etc/ba-dashboard:ro" "$DASHBOARD_IMAGE" >/dev/null
wait_for "the alert is on the page" shows '"alertname":"Muted"'
dashboard_configuration renamed "http://127.0.0.1:18880" >"$WORK/dashboard/new"
chmod 0644 "$WORK/dashboard/new"
mv "$WORK/dashboard/new" "$WORK/dashboard/ba-dashboard.yml"
docker kill -s HUP "$DASHBOARD_NAME" >/dev/null
wait_for "new configuration of ba-dashboard" shows '"renamed"'

step "ba-display"
mkdir "$WORK/display"
chmod 0755 "$WORK/display"
display_configuration here "http://127.0.0.1:18880" >"$WORK/display/ba-display.yml"
chmod 0644 "$WORK/display/ba-display.yml"
docker run -d --name "$DISPLAY_NAME" --network host --read-only --cap-drop ALL --security-opt no-new-privileges \
	-v "$WORK/display:/etc/ba-display:ro" "$DISPLAY_IMAGE" >/dev/null
wait_for "the muted alert is counted" screen_shows '"muted":1'
image_shows "state: 1 alert" || fail "wrong image" # The other one is not muted.
display_configuration renamed "http://127.0.0.1:18880" >"$WORK/display/new"
chmod 0644 "$WORK/display/new"
mv "$WORK/display/new" "$WORK/display/ba-display.yml"
docker kill -s HUP "$DISPLAY_NAME" >/dev/null
wait_for "new configuration of ba-display" screen_shows '"renamed"'

step "Stop"
for name in "$DISPLAY_NAME" "$DASHBOARD_NAME" "$NAME"; do
	docker stop -t 60 "$name" >/dev/null
	code=$(docker inspect --format '{{.State.ExitCode}}' "$name")
	[ "$code" = 0 ] || fail "exit code $code of $name"
done
echo "ok: the images work"
