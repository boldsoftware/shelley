set -eo pipefail
if [[ ! -e "$1" && ! -L "$1" ]]; then
    missing=$1
    parent=${missing%/*}
    while [[ -n "$parent" && ! -e "$parent" && ! -L "$parent" ]]; do
        missing=$parent
        parent=${missing%/*}
    done
    parent=$(cd -- "${parent:-/}" && pwd -P)
    printf 'missing\0%s/%s\0' "${parent%/}" "${missing##*/}"
    exit
fi
root=$(git -C "$1" rev-parse --show-toplevel)
common=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir)
reflog=$(git -C "$root" rev-parse --path-format=absolute --git-path logs/HEAD)
branch=$(git -C "$root" symbolic-ref --short -q HEAD || :)
commit=$(git -C "$root" rev-parse --verify -q HEAD || [[ $? == 1 ]])
printf 'checkout\0%s\0%s\0%s\0%s\0%s\0' "$root" "$common" "$reflog" "$branch" "$commit"
if [[ -e "$reflog" || -L "$reflog" ]]; then
    head -c 1048577 -- "$reflog"
fi
