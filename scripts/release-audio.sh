#!/usr/bin/env bash
# release-audio.sh — where a release gets the meeting-audio helper
# (tools/naozhi-audio) from, per macOS architecture: built on a macOS runner,
# or carried over from the previous release when nothing that decides its bytes
# has changed. The helper changes rarely and macOS runners queue for a long
# time, so most releases should not need one.
#
# Used by .github/workflows/release.yml:
#
#   plan OUT          (Linux) per architecture, put the previous release's
#                     helper into OUT or name the architecture for building;
#                     writes build=[..] and reused=[..] to $GITHUB_OUTPUT
#   build ARCH OUT    (macOS) build, sign ad hoc, write .sha256 and .fingerprint
#   check DIR         both helpers in DIR are complete and are this commit's
#   fingerprint ARCH  print the fingerprint
#
# The fingerprint is a SHA-256 over the architecture and the git object IDs of
# everything in the repository that decides the helper's bytes: the helper's
# tree, this script and release.yml. The macOS runner's toolchain is not in it
# (a Linux job cannot know it, and a newer compiler alone is no reason to
# rebuild); the fingerprint file records the one that built the helper. That
# file ships beside the helper as naozhi-audio-darwin-<arch>.fingerprint and is
# listed in checksums.txt, so it is covered by the release signature too.
#
# Reuse has to prove itself; whatever it cannot prove is built. A helper is
# reused only when the previous release publishes a fingerprint equal to this
# commit's, its checksums.txt passes the check a client of this tag would make
# (release-sign verify), and that checksums.txt vouches for both the
# fingerprint file and the helper downloaded. The reused helper is the same
# bytes, so the new checksums.txt (and its signature) covers it like a built one.
#
# Env:
#   RELEASE_AUDIO_FROM      tag to reuse from (default: the newest published
#                           release other than $GITHUB_REF_NAME)
#   RELEASE_AUDIO_FROM_DIR  a directory standing in for that release's assets,
#                           to try the logic without a release (needs
#                           RELEASE_AUDIO_FROM)
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

SCHEME="naozhi-audio-fingerprint-v1"
ARCHES="arm64 amd64"
INPUTS=(tools/naozhi-audio scripts/release-audio.sh .github/workflows/release.yml)

die() {
    echo "release-audio: $*" >&2
    exit 1
}

if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$@" | awk '{print $1}'; }
else
    # macOS ships shasum (Perl), not sha256sum.
    sha256() { shasum -a 256 "$@" | awk '{print $1}'; }
fi

is_sha256() { [[ "$1" =~ ^[0-9a-f]{64}$ ]]; }

asset() { echo "naozhi-audio-darwin-$1"; }

# inputs ARCH: one "name value" line per input of the fingerprint. Object IDs
# come from HEAD, so a working tree that differs from it is refused rather than
# described wrongly.
inputs() {
    local p id
    case " $ARCHES " in
        *" $1 "*) ;;
        *)
            echo "release-audio: unknown architecture '$1' (want one of: $ARCHES)" >&2
            return 1
            ;;
    esac
    if [ -n "$(git status --porcelain -- "${INPUTS[@]}")" ]; then
        echo "release-audio: ${INPUTS[*]} differ from HEAD; a fingerprint describes committed inputs only" >&2
        return 1
    fi
    echo "arch $1"
    for p in "${INPUTS[@]}"; do
        id=$(git rev-parse --verify --quiet "HEAD:$p") || return 1
        echo "$p $id"
    done
}

fingerprint() {
    local in
    in=$(inputs "$1") || return 1
    printf '%s\n%s\n' "$SCHEME" "$in" | sha256
}

# field FILE NAME: the value of the one "NAME value" line; nothing when the
# line is absent or repeated.
field() { awk -v k="$2" '$1 == k { n++; v = $2 } END { if (n == 1) print v }' "$1"; }

# listed SUMS NAME: NAME's checksum in a checksums.txt; nothing unless there is
# exactly one entry (a client refuses a duplicate, selfupdate.verifyChecksum).
listed() { awk -v a="$2" 'NF == 2 && $2 == a { n++; h = $1 } END { if (n == 1) print h }' "$1"; }

build() {
    local arch=$1 out=$2 name in fp swift_arch sha
    name=$(asset "$arch")
    [ "$(uname -s)" = Darwin ] || die "build needs macOS"
    # Before compiling: a tree that cannot be fingerprinted should fail now.
    in=$(inputs "$arch") || exit 1
    fp=$(fingerprint "$arch") || exit 1
    swift_arch=$arch
    if [ "$arch" = amd64 ]; then swift_arch=x86_64; fi

    mkdir -p "$out"
    tools/naozhi-audio/build.sh "$out/$name" "$swift_arch"
    # CI can only sign ad hoc; `naozhi upgrade` re-signs on the host
    # (selfupdate.InstallHelper). The identifier is what the TCC grants hang on.
    codesign -f -s - --identifier com.naozhi.audio "$out/$name"

    sha=$(sha256 "$out/$name")
    printf '%s  %s\n' "$sha" "$name" >"$out/$name.sha256"
    {
        echo "$SCHEME"
        echo "fingerprint $fp"
        echo "$in"
        echo "sha256 $sha"
        echo "built ${GITHUB_REF_NAME:-local} $(git rev-parse HEAD)"
        echo "swift $(swift --version 2>&1 | sed -n 1p)"
        echo "xcode $(xcodebuild -version 2>/dev/null | paste -sd' ' -)"
    } >"$out/$name.fingerprint"
    echo "release-audio: built $name (sha256 $sha, fingerprint $fp)"
}

# --- reuse -------------------------------------------------------------------
# PREV is the release reused from, PREV_ASSETS its asset names, $WORK/prev
# where its files are downloaded to. A function that returns non-zero says why
# in WHY; the caller then builds.

has() { grep -qxF -- "$1" <<<"$PREV_ASSETS"; }

prev_get() {
    if [ -n "${RELEASE_AUDIO_FROM_DIR:-}" ]; then
        cp "$RELEASE_AUDIO_FROM_DIR/$1" "$WORK/prev/$1"
    else
        gh release download "$PREV" --pattern "$1" --dir "$WORK/prev" --clobber
    fi
}

prev_prepare() {
    local tags t
    PREV=${RELEASE_AUDIO_FROM:-}
    if [ -z "$PREV" ]; then
        [ -z "${RELEASE_AUDIO_FROM_DIR:-}" ] || {
            WHY="RELEASE_AUDIO_FROM_DIR is set without RELEASE_AUDIO_FROM"
            return 1
        }
        tags=$(gh release list --exclude-drafts --limit 30 --json tagName,publishedAt \
            --jq 'sort_by(.publishedAt) | reverse | .[].tagName') || {
            WHY="cannot list the releases"
            return 1
        }
        for t in $tags; do
            if [ "$t" != "${GITHUB_REF_NAME:-}" ]; then
                PREV=$t
                break
            fi
        done
    fi
    [ -n "$PREV" ] || {
        WHY="there is no earlier release"
        return 1
    }
    if [ -n "${RELEASE_AUDIO_FROM_DIR:-}" ]; then
        PREV_ASSETS=$(ls -1 "$RELEASE_AUDIO_FROM_DIR")
    else
        PREV_ASSETS=$(gh release view "$PREV" --json assets --jq '.assets[].name')
    fi || {
        WHY="cannot list the assets of $PREV"
        return 1
    }
    mkdir -p "$WORK/prev"
    has checksums.txt && prev_get checksums.txt || {
        WHY="cannot get the checksums.txt of $PREV"
        return 1
    }
    if has checksums.txt.sig; then
        prev_get checksums.txt.sig || {
            WHY="cannot get the checksums.txt.sig of $PREV"
            return 1
        }
    fi
    # What a client built from this tag would accept of that release: nothing
    # to check while no key is embedded, a valid signature once one is.
    go run ./tools/release-sign verify -tag "$PREV" \
        -in "$WORK/prev/checksums.txt" -sig "$WORK/prev/checksums.txt.sig" || {
        WHY="the checksums.txt of $PREV does not pass release-sign verify"
        return 1
    }
}

# reuse ARCH OUT: put PREV's helper for ARCH into OUT with a fresh .sha256 and
# the fingerprint file it shipped with (which keeps saying which release built
# it, and with what toolchain).
reuse() {
    local arch=$1 out=$2 name want fpfile sums sha p changed=""
    name=$(asset "$arch")
    fpfile=$WORK/prev/$name.fingerprint
    sums=$WORK/prev/checksums.txt

    inputs "$arch" >"$WORK/inputs" && want=$(fingerprint "$arch") || {
        WHY="cannot compute this commit's fingerprint"
        return 1
    }
    has "$name.fingerprint" || {
        WHY="$PREV publishes no $name.fingerprint"
        return 1
    }
    has "$name" || {
        WHY="$PREV publishes no $name"
        return 1
    }
    prev_get "$name.fingerprint" || {
        WHY="cannot download $name.fingerprint from $PREV"
        return 1
    }
    sha=$(listed "$sums" "$name.fingerprint")
    is_sha256 "$sha" && [ "$(sha256 "$fpfile")" = "$sha" ] || {
        WHY="the checksums.txt of $PREV does not vouch for its $name.fingerprint"
        return 1
    }
    [ "$(sed -n 1p "$fpfile")" = "$SCHEME" ] || {
        WHY="$name.fingerprint of $PREV is not a $SCHEME file"
        return 1
    }
    if [ "$(field "$fpfile" fingerprint)" != "$want" ]; then
        for p in arch "${INPUTS[@]}"; do
            if [ "$(field "$fpfile" "$p")" != "$(field "$WORK/inputs" "$p")" ]; then
                changed="$changed $p"
            fi
        done
        WHY="changed since $PREV:${changed:- the fingerprint}"
        return 1
    fi
    prev_get "$name" || {
        WHY="cannot download $name from $PREV"
        return 1
    }
    sha=$(sha256 "$WORK/prev/$name")
    is_sha256 "$sha" && [ "$sha" = "$(listed "$sums" "$name")" ] || {
        WHY="$name of $PREV does not match its checksums.txt"
        return 1
    }
    [ "$sha" = "$(field "$fpfile" sha256)" ] || {
        WHY="$name of $PREV is not the file its fingerprint was made for"
        return 1
    }
    cp "$WORK/prev/$name" "$fpfile" "$out/" || {
        WHY="cannot copy $name into $out"
        return 1
    }
    printf '%s  %s\n' "$sha" "$name" >"$out/$name.sha256"
    WHY="sha256 $sha, built for $(awk '$1 == "built" { print $2 }' "$fpfile")"
}

json_list() {
    local s="" x
    for x in "$@"; do s="$s${s:+,}\"$x\""; done
    echo "[$s]"
}

plan() {
    local out=$1 arch ok=1
    local -a to_build=() reused=()
    mkdir -p "$out"
    WORK=$(mktemp -d)
    trap 'rm -rf "${WORK:?}"' EXIT
    WHY=""
    PREV=""
    PREV_ASSETS=""
    prev_prepare || ok=0
    for arch in $ARCHES; do
        if [ "$ok" = 1 ] && reuse "$arch" "$out"; then
            reused+=("$arch")
            echo "::notice title=naozhi-audio $arch::reused from $PREV ($WHY)"
        else
            to_build+=("$arch")
            echo "::notice title=naozhi-audio $arch::building on macOS: $WHY"
        fi
    done
    # ${a[@]+..}: an empty array is "unbound" to bash 3.2 under set -u.
    local b r
    b=$(json_list ${to_build[@]+"${to_build[@]}"})
    r=$(json_list ${reused[@]+"${reused[@]}"})
    echo "release-audio: build=$b reused=$r"
    if [ -n "${GITHUB_OUTPUT:-}" ]; then
        {
            echo "build=$b"
            echo "reused=$r"
        } >>"$GITHUB_OUTPUT"
    fi
}

check() {
    local dir=$1 arch name f sha fp
    for arch in $ARCHES; do
        name=$(asset "$arch")
        for f in "$name" "$name.sha256" "$name.fingerprint"; do
            [ -s "$dir/$f" ] || die "$dir/$f is missing"
        done
        sha=$(sha256 "$dir/$name")
        [ "$(cat "$dir/$name.sha256")" = "$sha  $name" ] || die "$name.sha256 is not the checksum of $name"
        [ "$(field "$dir/$name.fingerprint" sha256)" = "$sha" ] || die "$name.fingerprint was not made for this $name"
        fp=$(fingerprint "$arch") || exit 1
        [ "$(field "$dir/$name.fingerprint" fingerprint)" = "$fp" ] || die "$name.fingerprint is not this commit's ($fp)"
        echo "release-audio: $name ok (sha256 $sha, $(grep '^built ' "$dir/$name.fingerprint"))"
    done
}

case "${1:-}" in
    plan)
        [ $# -eq 2 ] || die "usage: plan OUT"
        plan "$2"
        ;;
    build)
        [ $# -eq 3 ] || die "usage: build ARCH OUT"
        build "$2" "$3"
        ;;
    check)
        [ $# -eq 2 ] || die "usage: check DIR"
        check "$2"
        ;;
    fingerprint)
        [ $# -eq 2 ] || die "usage: fingerprint ARCH"
        fingerprint "$2"
        ;;
    *)
        die "usage: plan OUT | build ARCH OUT | check DIR | fingerprint ARCH"
        ;;
esac
