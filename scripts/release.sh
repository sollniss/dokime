#!/usr/bin/env bash
# release.sh tags every published module (the root and each module under x/)
# with the same version. Run it from the repository root on a clean working
# copy:
#
#	scripts/release.sh v0.2.0
#
# Modules that require no other module of this repository are tagged on main.
# The others are released in waves: each wave sets its modules' requirements
# on the modules of earlier waves to the new version, commits, and tags that
# commit. The last wave also tidies the unpublished modules (examples/ and
# integration/). At the end, main points to the last wave. Nothing is pushed;
# the script prints the push command.
#
# go resolves the new tags from this repository instead of GitHub, so a
# release can be prepared before anything is pushed.
set -euo pipefail

readonly prefix=github.com/sollniss/dokime
version=${1:-}

die() {
	echo "release: $*" >&2
	exit 1
}

[[ $version =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] ||
	die "usage: $0 vX.Y.Z (got '${version}')"
[[ -f go.mod && $(awk '$1 == "module" { print $2 }' go.mod) == "$prefix" ]] ||
	die "run from the repository root"
root=$(pwd)

# gorel runs go in module mode and resolves the modules of this repository
# from the local git repository, which holds the new tags before any push.
gorel() {
	GOWORK=off GOFLAGS= GOPRIVATE="$prefix" \
		GIT_CONFIG_COUNT=1 \
		GIT_CONFIG_KEY_0="url.file://$root.insteadOf" \
		GIT_CONFIG_VALUE_0="https://$prefix" \
		go "$@"
}

# modpath prints the module path of a module directory.
modpath() {
	awk '$1 == "module" { print $2 }' "$1/go.mod"
}

# tagname prints the tag for a module directory: v1.2.3 for the root module
# and x/foo/v1.2.3 for a nested one.
tagname() {
	if [[ $1 == . ]]; then echo "$version"; else echo "${1#./}/$version"; fi
}

# deps prints the modules of this repository that a module directory requires,
# indirect requirements included.
deps() {
	awk -v p="$prefix" '
		$1 == "require" && $2 == "(" { block = 1; next }
		block && $1 == ")"           { block = 0; next }
		block                        { m = $1 }
		!block && $1 == "require"    { m = $2 }
		m != "" && (m == p || index(m, p "/") == 1) { print m }
		{ m = "" }
	' "$1/go.mod"
}

# Published modules: the root and everything under x/. examples/ and
# integration/ are not published and keep their replace directives.
mapfile -t dirs < <(echo .; find x -name go.mod -not -path '*/testdata/*' -exec dirname {} \; | sed 's|^|./|' | sort)
published=" "
for d in "${dirs[@]}"; do published+="$(modpath "$d") "; done
mapfile -t unpublished < <(find . -name go.mod -not -path './.*' -not -path './x/*' -not -path '*/vendor/*' -not -path '*/testdata/*' -not -path ./go.mod -exec dirname {} \; | sort)

# Preconditions.
[[ -z $(git status --porcelain) ]] || die "the working copy has changes; commit or move them first"
signs=$(git config --type=bool --get commit.gpgsign || true)$(git config --type=bool --get tag.gpgsign || true)
if [[ $signs == *true* && $(git config --get gpg.format || true) == ssh ]]; then
	ssh-add -l >/dev/null 2>&1 || die "no key in the SSH agent; git needs it to sign commits and tags"
fi
modcache=$(go env GOMODCACHE)
for d in "${dirs[@]}"; do
	tag=$(tagname "$d")
	if git show-ref --quiet --verify "refs/tags/$tag"; then
		die "tag $tag exists already"
	fi
	cached="$modcache/cache/download/$(modpath "$d")/@v/$version.mod"
	if [[ -e $cached ]]; then
		die "$cached exists from an earlier attempt and would be used instead of the new tag; remove it with:
	chmod -R u+w '$modcache/cache/download/$prefix' && rm -rf '$modcache/cache/download/$prefix' '$modcache/$prefix'*"
	fi
done

# The release works on a detached HEAD and moves main only at the end. A
# failed run deletes its tags and returns to where it started.
start=$(git rev-parse --verify 'main^{commit}')
branch=$(git symbolic-ref -q --short HEAD || true)
tags=()
rollback() {
	local status=$?
	((status == 0)) && return
	echo "release: failed; removing the tags and commits of this run" >&2
	for t in "${tags[@]+"${tags[@]}"}"; do git tag -d "$t" >/dev/null; done
	git checkout -q -f --detach "$start"
	git clean -q -f -d -- "${dirs[@]}" "${unpublished[@]+"${unpublished[@]}"}"
	if [[ -n $branch ]]; then git checkout -q "$branch"; fi
	exit "$status"
}
trap rollback EXIT
git checkout -q --detach "$start"

released=" "
remaining=("${dirs[@]}")
wave=0
while ((${#remaining[@]} > 0)); do
	wave=$((wave + 1))
	ready=()
	rest=()
	for d in "${remaining[@]}"; do
		ok=1
		for dep in $(deps "$d"); do
			if [[ $published == *" $dep "* && $released != *" $dep "* ]]; then
				ok=0
			fi
		done
		if ((ok)); then ready+=("$d"); else rest+=("$d"); fi
	done
	((${#ready[@]} > 0)) || die "requirement cycle between: ${remaining[*]}"

	echo "==> wave $wave: ${ready[*]}"
	if ((wave > 1)); then
		for d in "${ready[@]}"; do
			edits=()
			for dep in $(deps "$d"); do
				[[ $published == *" $dep "* ]] || continue
				edits+=("-require=$dep@$version" "-dropreplace=$dep")
			done
			(cd "$d" && gorel mod edit "${edits[@]}" && gorel mod tidy && gorel vet ./...)
		done
		# The unpublished modules replace every module of this repository, but
		# list the versions that the published ones now require.
		if ((${#rest[@]} == 0)); then
			for d in "${unpublished[@]+"${unpublished[@]}"}"; do
				(cd "$d" && gorel mod tidy && gorel vet ./...)
			done
		fi
		git add -A
		git commit -q -m "release: require $version of internal modules (step $wave)" \
			-m "Modules: ${ready[*]#./}"
	fi
	for d in "${ready[@]}"; do
		tag=$(tagname "$d")
		git tag -a -m "$tag" "$tag" HEAD
		tags+=("$tag")
		released+="$(modpath "$d") "
	done
	remaining=("${rest[@]+"${rest[@]}"}")
done

git branch -f main HEAD
if [[ -n $branch ]]; then git checkout -q "$branch"; fi
trap - EXIT

echo
echo "Tagged ${#tags[@]} modules with $version. Push with:"
echo "	git push --atomic origin main ${tags[*]}"
