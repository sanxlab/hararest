#!/bin/sh
# Upload a fresh cookie export to the home helper.
#   YouTube (default): Heroku picks it up within 30 minutes, or immediately on
#                      the next YouTube verification failure.
#   --facebook:        used on the home server only, from the next lookup on.
# Usage: deploy/home-helper/push-cookies.sh [--facebook] path/to/cookies.txt [user@host]
set -eu
name=cookies.txt
if [ "${1:-}" = --facebook ]; then
  name=facebook-cookies.txt
  shift
fi
file=${1:?usage: push-cookies.sh [--facebook] cookies.txt [user@host]}
host=${2:-ihsan@192.168.0.5}
dir=.local/share/hararest-home-helper
head -n 1 "$file" | grep -Eq '^# (Netscape )?HTTP Cookie File' || { echo 'not a Netscape cookie file' >&2; exit 1; }
if [ "$name" = facebook-cookies.txt ]; then
  awk -F '\t' '$1 ~ /facebook\.com$/ && $6 == "xs" { found = 1 } END { exit !found }' "$file" ||
    { echo 'no Facebook login in this file' >&2; exit 1; }
elif awk -F '\t' '$1 ~ /youtube\.com$/ { found = 1 } END { exit found }' "$file"; then
  echo 'no YouTube cookies in this file (Facebook? add --facebook)' >&2
  exit 1
fi
# Write to a temporary name then rename, so the helper never serves a partial file.
scp -q "$file" "$host:$dir/.$name.new"
ssh "$host" "chmod 600 $dir/.$name.new && mv $dir/.$name.new $dir/$name"
echo 'cookies uploaded'
