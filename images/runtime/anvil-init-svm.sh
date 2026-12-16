#!/bin/sh
set -eu

for compiler in /usr/local/bin/solc-[0-9]*; do
  version=${compiler##*/solc-}
  target="${HOME}/.svm/${version}/solc-${version}"
  test -x "${compiler}"
  mkdir -p "${HOME}/.svm/${version}"
  ln -sfnT "${compiler}" "${target}"
done
