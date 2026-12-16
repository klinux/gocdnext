#!/usr/bin/env bash
# Mock-PATH unit test for the docker plugin entrypoint. Stubs `docker` so no
# real daemon/registry is touched, and asserts the daemon-readiness wait:
# `docker build` only fires once `docker info` answers, and a daemon that
# never comes up fails with a clear message instead of racing into the
# cryptic "Cannot connect to the Docker daemon" one-liner (#build-image DinD).
set -uo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# Stub docker: log each subcommand; `info` fails until READY_AFTER calls have
# happened (simulating a DinD sidecar still starting), then succeeds; login/
# build/push just succeed.
cat >"$TMP/docker" <<'EOF'
#!/usr/bin/env bash
sub="$1"
printf '%s\n' "$sub" >>"$TMP_LOG"
[ "$sub" = build ] && printf 'ARG:%s\n' "$@" >>"$TMP_LOG"
case "$sub" in
    info)
        n=$(cat "$TMP_INFO_N" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$TMP_INFO_N"
        [ "$n" -ge "${READY_AFTER:-1}" ] && exit 0 || exit 1 ;;
    login|build|push) exit 0 ;;
    *) exit 0 ;;
esac
EOF
chmod +x "$TMP/docker"

fails=0
pass() { echo "PASS: $1"; }
fail() { echo "FAIL: $1"; fails=1; }

base_env=(
    PLUGIN_IMAGE=registry.example.com/org/app
    PLUGIN_TAGS=1.2.3
    PLUGIN_CONTEXT=platform/base-images
    PLUGIN_PUSH=true
)

echo "== 1. daemon not ready at first → waits, then builds + pushes =="
log="$TMP/log1"; : >"$log"; : >"$TMP/n1"
out=$(env "${base_env[@]}" READY_AFTER=3 PLUGIN_DAEMON_TIMEOUT=30 \
    TMP_LOG="$log" TMP_INFO_N="$TMP/n1" PATH="$TMP:$PATH" \
    bash "$HERE/entrypoint.sh" 2>&1)
rc=$?
[ "$rc" = 0 ] && pass "exit 0" || fail "exit $rc — $out"
grep -q build "$log" && pass "build ran" || fail "build did not run; log: $(tr '\n' ' ' <"$log")"
grep -q push "$log" && pass "push ran" || fail "push did not run"
# info must have been retried (>=3 calls) BEFORE build
if [ "$(grep -c '^info$' "$log")" -ge 3 ]; then pass "waited on docker info (>=3 polls)"; else fail "did not retry docker info"; fi

echo "== 2. daemon never ready → clear timeout error, NO build =="
log="$TMP/log2"; : >"$log"; : >"$TMP/n2"
out=$(env "${base_env[@]}" READY_AFTER=9999 PLUGIN_DAEMON_TIMEOUT=2 \
    TMP_LOG="$log" TMP_INFO_N="$TMP/n2" PATH="$TMP:$PATH" \
    bash "$HERE/entrypoint.sh" 2>&1)
rc=$?
[ "$rc" = 1 ] && pass "exit 1 on timeout" || fail "expected exit 1, got $rc"
case "$out" in *"Docker daemon not reachable"*) pass "clear timeout message" ;; *) fail "missing clear message; got: $out" ;; esac
grep -q build "$log" && fail "build must NOT run when daemon never came up" || pass "no build on dead daemon"

echo "== 3. the job's proxy reaches RUN steps, by name only =="
PROXY_ENV=(HTTP_PROXY=http://u:SENTINEL@proxy:3128 HTTPS_PROXY=http://u:SENTINEL@proxy:3128
    https_proxy=http://u:SENTINEL@proxy:3128 NO_PROXY=.svc JAVA_TOOL_OPTIONS=-Dhttps.proxyHost=proxy)
build_with() { # build_with <logfile> <env...>
    : >"$1"; : >"$TMP/n"
    out=$(env -u HTTP_PROXY -u HTTPS_PROXY -u NO_PROXY -u http_proxy -u https_proxy -u no_proxy -u JAVA_TOOL_OPTIONS \
        "${base_env[@]}" "${@:2}" TMP_LOG="$1" TMP_INFO_N="$TMP/n" PATH="$TMP:$PATH" bash "$HERE/entrypoint.sh" 2>&1) \
        || fail "exit $? — $out"
}
has() { grep -qx -- "ARG:$2" "$1"; }
log="$TMP/log3"; build_with "$log" "${PROXY_ENV[@]}"
for n in HTTP_PROXY HTTPS_PROXY https_proxy NO_PROXY JAVA_TOOL_OPTIONS; do
    has "$log" "$n" && pass "$n passed" || fail "$n not passed"
done
has "$log" http_proxy && fail "unset http_proxy must not be passed" || pass "unset name left out"
grep -q SENTINEL "$log" && fail "proxy value on argv" || pass "proxy value off argv"
case "$out" in *SENTINEL*) fail "proxy value in the log" ;; *) pass "proxy value off the log" ;; esac

log="$TMP/log4"; build_with "$log" "${PROXY_ENV[@]}" PLUGIN_BUILD_ARGS="https_proxy=http://mine:1,A=b"
{ has "$log" https_proxy || has "$log" HTTPS_PROXY; } && fail "must not override the user's build-arg" || pass "user's build-arg wins in both spellings"
has "$log" HTTP_PROXY && pass "the others are still passed" || fail "HTTP_PROXY missing"

log="$TMP/log5"; build_with "$log" JAVA_TOOL_OPTIONS=-Xmx1g NO_PROXY=x
grep -q 'ARG:--build-arg' "$log" && fail "no proxy: nothing may be added" || pass "no proxy, no extra build-args"

if [ "$fails" = 0 ]; then echo "ALL PASS"; else echo "SOME FAILED"; exit 1; fi
