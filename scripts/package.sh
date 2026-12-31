#!/usr/bin/env bash
# Run from the repository root. Only the embedded application goes into each archive.
set -euo pipefail

archives=()
for target in darwin-arm64 darwin-amd64 linux-amd64 linux-arm64 windows-amd64 windows-arm64; do
    os=${target%-*}
    arch=${target#*-}
    dir="dist/bin/$target"
    binary=db-lab
    if [[ $os == windows ]]; then
        binary=db-lab.exe
    fi
    mkdir -p "$dir"
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false -o "$dir/$binary" .

    if [[ $os == windows ]]; then
        archive="leaflab-$target.zip"
        zip -q -X -j - "$dir/$binary" > "dist/$archive"
        unzip -tq "dist/$archive"
    else
        archive="leaflab-$target.tar.gz"
        COPYFILE_DISABLE=1 tar -czf "dist/$archive" -C "$dir" "$binary"
        tar -tzf "dist/$archive"
    fi
    archives+=("$archive")
done

cd dist
shasum -a 256 "${archives[@]}" > SHA256SUMS
shasum -a 256 -c SHA256SUMS
