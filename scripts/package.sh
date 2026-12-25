#!/usr/bin/env bash
# Run from the repository root. Build only for the host: the smoke test runs the result.
set -euo pipefail

version=${1:-dev}
if [[ ! $version =~ ^(dev(-[0-9a-f]+)?|[0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
  echo 'Expected a version like 1.2.3 or dev' >&2
  exit 1
fi

export CGO_ENABLED=1
os=$(go env GOOS)
name=nuka-chau-$os-$(go env GOARCH)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bundle=$work/$name
mkdir -p "$bundle/adapters" "$bundle/licenses/go"

ldflags="-s -w -X github.com/plasticfiresam/nuka-chau/internal/app.version=$version"
if [[ $os == linux ]]; then
  # Don't require the runner's glibc on the user's machine.
  ldflags+=" -linkmode=external -extldflags=-static"
fi
go build -mod=readonly -trimpath -buildvcs=false -tags netgo,osusergo,sqlite_omit_load_extension \
  -ldflags "$ldflags" -o "$bundle/nuka-chau" ./cmd/nuka-chau
cp README.md GUIDE.md "$bundle/"
cp "$(go env GOROOT)/LICENSE" "$bundle/licenses/go/"
go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Dir}}{{end}}{{end}}' ./cmd/nuka-chau |
  sort -u | while read -r module dir; do
    [[ -n $module ]] || continue
    mkdir -p "$bundle/licenses/$module"
    cp "$dir/LICENSE" "$bundle/licenses/$module/"
    if [[ -f $dir/NOTICE ]]; then cp "$dir/NOTICE" "$bundle/licenses/$module/"; fi
  done

# Never ship the developer's node_modules or npm configuration.
cp adapters/*.cjs adapters/package.json adapters/package-lock.json "$bundle/adapters/"
# npm can treat a symlinked --prefix (including /var on macOS) as a linked package.
(
  cd -P "$bundle/adapters"
  npm ci --omit=dev --ignore-scripts --no-bin-links --no-audit --no-fund
)
COPYFILE_DISABLE=1 tar -C "$work" -czf "$work/$name.tar.gz" "$name"

# Run outside the checkout, via the same symlink layout used by Homebrew.
(
  cd "$work"
  mkdir install bin project
  tar -xzf "$name.tar.gz" -C install
  ln -s "../install/$name/nuka-chau" bin/nuka-chau
  export NUKA_CACHE_DIR="$PWD/index"
  [[ $(bin/nuka-chau --version) == "nuka-chau $version" ]]
  echo '<?php class Price { public static function total() { return 12; } }' > project/Price.php
  echo '<?php class Cart { public function get() { return Price::total(); } }' > project/Cart.php
  bin/nuka-chau -root project -adapter php -from 'Price.php#Price.total' -context |
    jq -e 'any(.items[]; .path == "Cart.php" and .score == 100 and .operation == "call")'
  bin/nuka-chau index -root project -adapter php -json | jq -e '.reused == 2 and .updated == 0'
  mkdir -p project/app/{utils,pages}
  echo 'export function quote() { return 1 }' > project/app/utils/quote.ts
  echo '<template>{{ quote() }}</template>' > project/app/pages/price.vue
  bin/nuka-chau -root project -adapter nuxt -from 'app/utils/quote.ts#quote' -no-cache -json |
    jq -e 'any(.files[]; .path == "app/pages/price.vue" and .level == 1)'
)

mkdir -p dist
mv "$work/$name.tar.gz" dist/
echo "Built dist/$name.tar.gz"
