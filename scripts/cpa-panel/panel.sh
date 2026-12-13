#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
version=v1.29.6
sha=d3fdd62f5d33c3fd78fd0d40d14661671789381e67be424bb6280f6b1cc9521f
cache=${XDG_CACHE_HOME:-$HOME/.cache}/cpa-panel/$version
mkdir -p "$cache"
file=$cache/management.html
if [[ ! -f $file ]]; then
  gh release download "$version" -R router-for-me/Cli-Proxy-API-Management-Center -p management.html -D "$cache"
fi
printf '%s  %s\n' "$sha" "$file" | sha256sum -c -
case ${1:-serve} in
  serve) exec python3 -m http.server "${PORT:-3001}" --bind 127.0.0.1 --directory "$cache" ;;
  test) CPA_PANEL_HTML="$file" go test -count=1 -v -run '^TestCodexPanel$' . ;;
  *) echo 'Usage: bash panel.sh [serve|test]' >&2; exit 2 ;;
esac
