#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "${script_dir}/../.." && pwd)"

version="${STACKLAB_RELEASE_VERSION:-0.0.0-dev}"
deb_version="${STACKLAB_DEB_VERSION:-${version}}"
goarch="${STACKLAB_RELEASE_GOARCH:-amd64}"
package_name="${STACKLAB_DEB_PACKAGE_NAME:-stacklab}"
output_dir="${STACKLAB_RELEASE_OUTPUT_DIR:-${repo_root}/dist/release}"
artifact_name="stacklab-${version}-linux-${goarch}"
artifact_dir="${STACKLAB_RELEASE_STAGE_DIR:-${output_dir}/${artifact_name}}"

sha256_file() {
  local target="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "${target}"
    return 0
  fi
  if command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "${target}"
    return 0
  fi
  echo "missing required command: sha256sum or shasum" >&2
  exit 1
}

case "${goarch}" in
  amd64) deb_arch="amd64" ;;
  arm64) deb_arch="arm64" ;;
  *)
    echo "Unsupported GOARCH for Debian package: ${goarch}" >&2
    exit 1
    ;;
esac

if ! command -v dpkg-deb >/dev/null 2>&1; then
  echo "missing required command: dpkg-deb" >&2
  exit 1
fi

if [[ ! -d "${artifact_dir}" ]]; then
  echo "release artifact directory not found: ${artifact_dir}" >&2
  echo "run scripts/release/build-artifact.sh first" >&2
  exit 1
fi

for required_file in LICENSE NOTICE THIRD_PARTY_NOTICES.md; do
  if [[ ! -f "${artifact_dir}/${required_file}" ]]; then
    echo "release artifact file not found: ${artifact_dir}/${required_file}" >&2
    exit 1
  fi
done

pkg_root="${output_dir}/${package_name}_${deb_version}_${deb_arch}.pkg"
deb_path="${output_dir}/${package_name}_${deb_version}_${deb_arch}.deb"
sha_path="${deb_path}.sha256"
doc_dir="${pkg_root}/usr/share/doc/${package_name}"

rm -rf "${pkg_root}" "${deb_path}" "${sha_path}"
mkdir -p \
  "${pkg_root}/DEBIAN" \
  "${pkg_root}/usr/lib/stacklab/bin" \
  "${pkg_root}/usr/lib/stacklab/frontend" \
  "${pkg_root}/usr/lib/stacklab/metadata" \
  "${doc_dir}/examples" \
  "${pkg_root}/usr/share/stacklab/examples" \
  "${pkg_root}/lib/systemd/system" \
  "${pkg_root}/etc/stacklab"

install -m 0755 "${artifact_dir}/bin/stacklab" "${pkg_root}/usr/lib/stacklab/bin/stacklab"
install -m 0755 "${artifact_dir}/bin/stacklab-docker-admin-helper" "${pkg_root}/usr/lib/stacklab/bin/stacklab-docker-admin-helper"
install -m 0755 "${artifact_dir}/bin/stacklab-workspace-admin-helper" "${pkg_root}/usr/lib/stacklab/bin/stacklab-workspace-admin-helper"
install -m 0755 "${artifact_dir}/bin/stacklab-self-update-helper" "${pkg_root}/usr/lib/stacklab/bin/stacklab-self-update-helper"
install -m 0755 "${artifact_dir}/bin/stacklab-hosts-helper" "${pkg_root}/usr/lib/stacklab/bin/stacklab-hosts-helper"
install -m 0755 "${artifact_dir}/bin/stacklab-backup-helper" "${pkg_root}/usr/lib/stacklab/bin/stacklab-backup-helper"
install -m 0644 "${repo_root}/packaging/systemd/stacklab-hosts.sudoers.example" "${doc_dir}/examples/stacklab-hosts.sudoers.example"
install -m 0644 "${repo_root}/packaging/systemd/stacklab-backup.sudoers.example" "${doc_dir}/examples/stacklab-backup.sudoers.example"
cp -R "${artifact_dir}/frontend/dist" "${pkg_root}/usr/lib/stacklab/frontend/dist"
cp -R "${artifact_dir}/metadata/." "${pkg_root}/usr/lib/stacklab/metadata/"
cp -R "${artifact_dir}/monitoring" "${pkg_root}/usr/lib/stacklab/monitoring"
cp -R "${artifact_dir}/maintenance" "${pkg_root}/usr/lib/stacklab/maintenance"
install -m 0644 "${repo_root}/packaging/debian/stacklab.service" "${pkg_root}/lib/systemd/system/stacklab.service"
install -m 0600 "${repo_root}/packaging/debian/stacklab.env" "${pkg_root}/etc/stacklab/stacklab.env"
install -m 0644 "${repo_root}/packaging/systemd/stacklab-docker-admin.sudoers.example" "${doc_dir}/examples/stacklab-docker-admin.sudoers.example"
install -m 0644 "${repo_root}/packaging/systemd/stacklab-workspace-admin.sudoers.example" "${doc_dir}/examples/stacklab-workspace-admin.sudoers.example"
install -m 0644 "${repo_root}/packaging/systemd/stacklab-self-update.sudoers.example" "${doc_dir}/examples/stacklab-self-update.sudoers.example"
# Operational examples must survive minimal-image /usr/share/doc exclusions.
for example in "${doc_dir}/examples/"*.example; do
  install -m 0644 "${example}" "${pkg_root}/usr/share/stacklab/examples/"
done
install -m 0644 "${artifact_dir}/NOTICE" "${doc_dir}/NOTICE"

cat > "${doc_dir}/copyright" <<'EOF'
Stacklab
========

Upstream source: https://github.com/krbob/stacklab
Upstream contact: https://github.com/krbob/stacklab/issues
Copyright: 2026 Krzysztof Bobiński and Stacklab contributors

Stacklab is licensed under the Apache License, Version 2.0. On Debian systems,
the complete license text is available at:

  /usr/share/common-licenses/Apache-2.0

Third-party copyright and license information
=============================================

EOF
cat "${artifact_dir}/THIRD_PARTY_NOTICES.md" >> "${doc_dir}/copyright"
chmod 0644 "${doc_dir}/copyright"

cat > "${pkg_root}/DEBIAN/control" <<EOF
Package: ${package_name}
Version: ${deb_version}
Section: admin
Priority: optional
Architecture: ${deb_arch}
Maintainer: Krzysztof Bobiński <krzysztof@bobinski.net>
Homepage: https://github.com/krbob/stacklab
Depends: restic (>= 0.14), rclone (>= 1.60), tar, openssh-client, acl, adduser, systemd, docker.io | docker-ce | moby-engine, docker-cli | docker-ce-cli | moby-cli | docker.io (<< 26.0), docker-compose | docker-compose-plugin, git
Recommends: ca-certificates, python3 (>= 3.9), python3-yaml
Description: Host-native web control panel for Docker Compose stacks
 Stacklab is a host-native web control panel for managing Docker Compose stacks
 on a single Linux server.
EOF

cat > "${pkg_root}/DEBIAN/conffiles" <<'EOF'
/etc/stacklab/stacklab.env
EOF

install -m 0755 "${repo_root}/packaging/debian/postinst" "${pkg_root}/DEBIAN/postinst"
install -m 0755 "${repo_root}/packaging/debian/prerm" "${pkg_root}/DEBIAN/prerm"

dpkg-deb --build --root-owner-group "${pkg_root}" "${deb_path}"
(
  cd "${output_dir}"
  sha256_file "$(basename "${deb_path}")" > "$(basename "${sha_path}")"
)

echo "Debian package created:"
echo "  ${deb_path}"
echo "  ${sha_path}"
