#!/usr/bin/env bash
# Renders the images that represent the site outside it:
#   assets/images/social-card.png   1200x630 link preview (og:image), from social-card.html
#   static/apple-touch-icon.png     180x180 home screen icon: the mark on the light ground, inset
#                                   for the rounded mask (iOS fills transparency with black)
#   static/icon.png                 512x512, the same, for the directories that list Kazari
# Rerun it after changing social-card.html, the hero headline or the mark, and commit the PNGs.
# Needs chromium and rsvg-convert (pacman -S chromium librsvg).
set -euo pipefail
cd "$(dirname "$0")"

mkdir -p assets/images
chromium --headless --disable-gpu --hide-scrollbars --force-device-scale-factor=1 \
  --window-size=1200,630 --virtual-time-budget=5000 \
  --screenshot="$PWD/assets/images/social-card.png" "file://$PWD/social-card.html"

icon='<svg xmlns="http://www.w3.org/2000/svg" viewBox="-8 -8 48 48"><rect x="-8" y="-8" width="48" height="48" fill="#edefea"/><g fill="none"><path stroke="#222621" stroke-width="1.6" d="M17.91 8.87L19.75 1.99M19.93 9.19L23.25 3.44M21.90 10.10L26.25 5.75M23.64 11.59L28.56 8.75M24.98 13.59L30.01 12.25M25.78 16L30.50 16M25.91 18.66L30.01 19.75M25.30 21.37L28.56 23.25M23.93 23.93L26.25 26.25M21.85 26.13L23.25 28.56M19.15 27.76L19.75 30.01M16 28.66L16 30.50M12.85 27.76L12.25 30.01M10.15 26.13L8.75 28.56M8.07 23.93L5.75 26.25M6.70 21.37L3.44 23.25M6.09 18.66L1.99 19.75M6.22 16L1.50 16M7.02 13.59L1.99 12.25M8.36 11.59L3.44 8.75M10.10 10.10L5.75 5.75M12.07 9.19L8.75 3.44M14.09 8.87L12.25 1.99"/><path stroke="#5b57a3" stroke-width="2.4" d="M16 10.4V1.5"/></g></svg>'
rsvg-convert -w 180 -h 180 -o static/apple-touch-icon.png <<<"$icon"
rsvg-convert -w 512 -h 512 -o static/icon.png <<<"$icon"

file assets/images/social-card.png static/apple-touch-icon.png static/icon.png
