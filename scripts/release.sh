#!/usr/bin/env bash
# WHAT: Build and package the main BlazeAI executable for GitHub Releases.
# HOW: Require a clean main branch and an unused tag, cross-compile without CGO
# with the tag stamped into the binary, package public files and the Linux user
# installer, write and sign dist/ artifacts, then create the local tag.
set -euo pipefail

if [[ $# -ne 1 ]]; then
  printf 'Usage: bash scripts/release.sh vMAJOR.MINOR.PATCH\n' >&2
  exit 1
fi

tag="$1"
if [[ ! "$tag" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf 'Invalid release version: %s; expected vMAJOR.MINOR.PATCH\n' "$tag" >&2
  exit 1
fi

for tool in go tar sha256sum mktemp; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    printf 'Release build requires %s\n' "$tool" >&2
    exit 1
  fi
done

repo_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cd -- "$repo_root"

if ! command -v git >/dev/null 2>&1; then
  printf 'Release build requires git\n' >&2
  exit 1
fi
if ! git rev-parse --verify --quiet HEAD >/dev/null; then
  printf 'Release requires at least one commit\n' >&2
  exit 1
fi
if [[ "$(git rev-parse --abbrev-ref HEAD)" != main ]]; then
  printf 'Release must be built from the main branch\n' >&2
  exit 1
fi
if [[ -n "$(git status --porcelain)" ]]; then
  printf 'Release requires a clean working tree\n' >&2
  exit 1
fi
if git rev-parse --verify --quiet "refs/tags/$tag" >/dev/null; then
  printf 'Tag already exists: %s\n' "$tag" >&2
  exit 1
fi

output_dir="$repo_root/dist/$tag"
if [[ -e "$output_dir" ]]; then
  printf 'Release output already exists: %s; remove it explicitly before rebuilding\n' "$output_dir" >&2
  exit 1
fi

work_dir="$(mktemp -d -t blazeai-release.XXXXXX)"
trap 'rm -rf -- "$work_dir"' EXIT
artifacts_dir="$work_dir/$tag"
mkdir -- "$artifacts_dir"

for target in linux/amd64 linux/arm64; do
  os="${target%/*}"
  arch="${target#*/}"
  package_name="blazeai_${tag#v}_${os}_${arch}"
  package_dir="$work_dir/$package_name"

  printf 'Building %s...\n' "$target"
  mkdir -- "$package_dir"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags="-s -w -X github.com/mariusg0000/blazeai/internal/buildinfo.Version=$tag" -o "$package_dir/blazeai" .
  cp -- README.md LICENSE "$package_dir/"
  cp -- scripts/install.sh "$package_dir/"

  tar -czf "$artifacts_dir/$package_name.tar.gz" -C "$package_dir" blazeai README.md LICENSE install.sh
done

(
  cd -- "$artifacts_dir"
  sha256sum *.tar.gz > checksums.txt
)
if [[ -z "${BLAZEAI_RELEASE_KEY:-}" || ! -f "$BLAZEAI_RELEASE_KEY" ]]; then
  printf 'Release requires BLAZEAI_RELEASE_KEY set to an existing private key file\n' >&2
  exit 1
fi
go run ./scripts/release-sign sign "$BLAZEAI_RELEASE_KEY" "$artifacts_dir/checksums.txt"
mkdir -p -- "$repo_root/dist"
mv -- "$artifacts_dir" "$output_dir"
git tag "$tag"
printf 'Release artifacts ready: %s\n' "$output_dir"
