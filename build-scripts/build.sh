#!/bin/bash

type=$1

if [ "$type" != "client" ] && [ "$type" != "server" ]; then
    echo "Usage: $0 [client|server]"
    exit 1
fi

if [ "$GITHUB_REF" != "" ]; then
    commit=$(echo "$GITHUB_SHA" | head -c 7);
    branch=${GITHUB_REF#refs/heads/};
    if [ "$branch" = "master" ]; then
        version="$commit"
    else
        version="$commit ($branch)"
    fi
elif git rev-parse --verify HEAD >/dev/null 2>&1; then
    commit=$(git rev-parse HEAD | head -c 7);
    branch=$(git rev-parse --abbrev-ref HEAD);
    if [ "$branch" = "master" ]; then
        version="$commit"
    else
        version="$commit ($branch)"
    fi
    version="$version - UNOFFICIAL BUILD"
else
   version="UNOFFICIAL BUILD"
fi

dstArch="$GOARCH"
if [ "$dstArch" = "386" ]; then
    dstArch="i386"
fi

dstName="engarde-$type"
if [ "$GOOS" = "windows" ]; then
    dstName="$dstName.exe"
fi

echo "Building $type for $GOOS $dstArch - ver. $version"
build_args=()
if [[ "$WEBMANAGER" == 0 ]]; then
    build_args+=(-tags=headless)
fi
go build "${build_args[@]}" -ldflags "-s -w -X 'main.Version=$version'" -o dist/$GOOS/$dstArch/$dstName ./cmd/engarde-$type
