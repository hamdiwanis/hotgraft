#!/bin/sh
# Takes the place of docker for TestContainer, on Linux and as root:
#
#	HOTGRAFT_E2E_DOCKER=$PWD/e2e/testdata/docker.sh go test -tags e2e -v -run TestContainer ./e2e
#
# "run" gives the command its own root folder, mounts, processes and
# environment, but there is no image: programs, network and Go are the
# machine's. It knows only the options the test uses.
set -eu

state=${TMPDIR:-/tmp}/docker-sh
case $1 in
pull) exit ;;
rm) # rm -f NAME
	kill -9 "$(cat "$state/$3.pid")"
	exit ;;
run) shift ;;
*) echo "$0: $1 is not supported" >&2; exit 2 ;;
esac

if [ -z "${DOCKER_SH_ROOT-}" ]; then
	# The first process of a pid namespace takes all others with it.
	DOCKER_SH_ROOT=$(mktemp -d)
	trap 'rmdir "$DOCKER_SH_ROOT"' EXIT
	export DOCKER_SH_ROOT
	mkdir -p "$state"
	unshare --mount --pid --fork --kill-child "$0" run "$@" &
	for a; do [ "${prev-}" != --name ] || name=$a; prev=$a; done
	echo $! >"$state/$name.pid"
	code=0
	wait $! || code=$?
	rm "$state/$name.pid"
	rmdir "$state" 2>/dev/null || true
	exit $code
fi

root=$DOCKER_SH_ROOT dir=/ env=
mount -t tmpfs tmpfs "$root"
for d in /*; do
	if [ -L "$d" ]; then
		cp -P "$d" "$root/"
	elif [ -d "$d" ] && [ "$d" != /proc ] && [ "$d" != /go ]; then
		mkdir "$root$d"
		mount --rbind "$d" "$root$d"
	fi
done
mkdir "$root/proc" "$root/go"
mount -t proc proc "$root/proc"
while :; do
	case $1 in
	--rm) shift ;;
	--name | -p) shift 2 ;;
	-w) dir=$2; shift 2 ;;
	-e) env="$env $2"; shift 2 ;;
	-v)
		from=${2%%:*} to=${2#*:}
		mkdir -p "$root${to%:ro}"
		mount --bind "$from" "$root${to%:ro}"
		shift 2 ;;
	-*) echo "$0: run $1 is not supported" >&2; exit 2 ;;
	*) shift; break ;; # the image
	esac
done
go=$(go env GOROOT)/bin
# The machine's build cache has a list of the files of each module version. The
# test gives every checkout the same version: goindex=0 leaves the list out.
# $env is split: no value the test uses has a space.
# shellcheck disable=SC2086
exec chroot "$root" /usr/bin/env -i HOME=/root GOPATH=/go GOTOOLCHAIN=local GODEBUG=goindex=0 PATH="/go/bin:$go:/usr/sbin:/usr/bin:/sbin:/bin" $env \
	sh -c 'cd "$0" && exec "$@"' "$dir" "$@"
