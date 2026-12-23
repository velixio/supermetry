#!/usr/bin/env bash
# Installs what the browser tests need and GitHub's ubuntu-26.04 image lacks.
#
#   scripts/ci-browser-packages.sh <chromium|all> <directory for the downloads>
#
# "playwright install --with-deps" would load three times as much for WebKit, and
# several fonts nothing here uses. Chromium and Firefox find all their libraries
# on the image. If a new Playwright version needs another one, its error names it.
#
# The workflow caches the directory, so normally nothing comes from the mirror.
# If it does, each try has a time limit, keeps what is already there and moves on
# to the next mirror: a slow mirror sends too steadily for apt's own time limit.
set -euo pipefail

browsers="$1"
debs="$2"
try_seconds="${TRY_SECONDS:-120}"

# Without these, Chinese, Japanese, Korean, Hindi and Bengali text is drawn as
# boxes of another width, and narrow-translations.spec.ts measures those.
packages=(fonts-freefont-ttf fonts-wqy-zenhei)
if [ "$browsers" = all ]; then
  # WebKit. Playwright takes libx264 as the sign that H.264 can be played.
  packages+=(
    libavif16 libevent-2.1-7t64 libflite1 libgles2 libgraphene-1.0-0
    libgstreamer-gl1.0-0 libgstreamer-plugins-bad1.0-0 libgstreamer-plugins-base1.0-0
    libgtk-4-1 libharfbuzz-icu0 libhyphen0 libmanette-0.2-0 libopus0 libsecret-1-0
    libsoup-3.0-0 libwayland-server0 libx264-165
  )
fi

# Without package sources apt can only use these files and what is installed.
install_debs() {
  compgen -G "$debs/*.deb" >/dev/null || return 0 # the image has them all
  sudo apt-get install -y -q --no-install-recommends \
    -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=/dev/null "$debs"/*.deb
}

mkdir -p "$debs"
if compgen -G "$debs/*.deb" >/dev/null; then
  if install_debs; then exit 0; fi
  echo "The cached packages do not fit this image; loading them again."
  rm -f "$debs"/*.deb
fi

download() {
  sudo timeout -k 10 "$try_seconds" sh -c '
    archives="$1"; shift
    apt-get update -q &&
      apt-get install -y -q --no-install-recommends --download-only -o Dir::Cache::archives="$archives" "$@"
  ' sh "$debs" "${packages[@]}"
}

for try in 1 2 3; do
  if download; then
    # apt's own folder for unfinished files is closed to the cache step.
    sudo rm -rf "$debs/partial" "$debs/lock"
    install_debs
    exit 0
  fi
  echo "Try $try to load the packages failed or took more than $try_seconds seconds."
  # The image lists its mirrors in this file, the preferred one first.
  if [ -f /etc/apt/apt-mirrors.txt ]; then sudo sed -i '1{$!d}' /etc/apt/apt-mirrors.txt; fi
done
echo "The packages for the browser tests could not be loaded." >&2
exit 1
