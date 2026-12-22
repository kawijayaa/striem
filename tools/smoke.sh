#!/bin/sh
# Runs an image with the README's flags on a small deployment and checks that
# it becomes healthy, answers, outlives a query built to exhaust it, and stops
# cleanly. Usage: tools/smoke.sh IMAGE
set -eu
image=$1
name=striem-smoke-$$
port=${SMOKE_PORT:-18199}
key=smoke-0123456789abcdef0123456789abcdef
dir=$(mktemp -d)
trap 'docker rm -f "$name" >/dev/null 2>&1 || true; rm -rf "$dir"' EXIT
fail() { echo "FAIL: $1" >&2; docker logs "$name" >&2 || true; exit 1; }

cat > "$dir/challenge.yaml" <<YAML
challengeName: Smoke
flag: flag{smoke}
questions:
  - {id: who, title: Who, prompt: "Which user?", acceptedAnswers: [bob]}
datasets:
  - {name: logs, table: Logs, path: logs.ndjson, timestampPath: ts}
YAML
printf '{"ts":"2026-01-01T00:00:00Z","user":"alice"}\n{"ts":"2026-01-01T01:00:00Z","user":"bob"}\n' > "$dir/logs.ndjson"
chmod -R a+rX "$dir"

docker run -d --name "$name" -p "127.0.0.1:$port:8080" -v "$dir:/config:ro" \
  -e STRIEM_CONFIG=/config/challenge.yaml -e STRIEM_ACCESS_KEY="$key" \
  --read-only --cap-drop ALL --security-opt no-new-privileges:true \
  --memory 1g --pids-limit 256 "$image" >/dev/null

tries=0
until [ "$(docker inspect -f '{{.State.Health.Status}}' "$name")" = healthy ]; do
  tries=$((tries + 1))
  [ "$(docker inspect -f '{{.State.Running}}' "$name")" = true ] || fail "it exited"
  [ "$tries" -lt 60 ] || fail "not healthy after a minute"
  sleep 1
done

# ask QUERY prints the response and the status.
ask() {
  curl -sS -m 20 -w ' %{http_code}' -H "Authorization: Bearer $key" -H 'Content-Type: application/json' \
    -H 'X-Striem-Request: 1' --data-binary "{\"query\":\"$1\"}" "http://127.0.0.1:$port/api/query"
}
case $(ask 'Logs | where user has \"bob\" | project user') in
  *'[["bob"]]'*' 200') ;;
  *) fail "query" ;;
esac
case $(ask 'print datetime_utc_to_local(datetime(2026-01-01), \"Australia/Sydney\")') in
  *'2026-01-01T11:00:00Z'*' 200') ;;
  *) fail "time zones" ;;
esac
status=$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/api/schema")
[ "$status" = 401 ] || fail "schema without the key: $status"

before=$(docker inspect -f '{{.State.Pid}}' "$name")
case $(ask 'range i from 1 to 15000000 step 1 | extend a = i * 1.5, b = i * 2.5 | sort by a desc') in
  *memory*' 400') ;;
  *) fail "a query past its memory" ;;
esac
case $(ask 'Logs | count') in *'[[2]]'*' 200') ;; *) fail "query after exhaustion" ;; esac
[ "$(docker inspect -f '{{.State.Pid}}' "$name")" = "$before" ] || fail "the server restarted"

docker stop -t 15 "$name" >/dev/null
code=$(docker inspect -f '{{.State.ExitCode}}' "$name")
[ "$code" = 0 ] || fail "exit code $code"
echo "smoke test passed"
