#!/bin/sh
set -eu
src=$(go list -m -f '{{.Dir}}' github.com/router-for-me/CLIProxyAPI/v8)
work=$(mktemp -d /tmp/home-cpa-feedback.XXXXXXXX)
case "$work" in /tmp/home-cpa-feedback.????????) ;; *) exit 1 ;; esac
trap 'chmod -R u+w "$work"; rm -rf -- "${work:?}"' EXIT
cp -R "$src/." "$work/"
chmod u+w "$work/internal/pluginhost"
cp internal/home/testdata/cpa_feedback_test.go "$work/internal/pluginhost/"
(cd "$work" && GOWORK=off go test -p 4 -count=1 -run '^TestHomeQuotaWire$' -v ./internal/pluginhost)
