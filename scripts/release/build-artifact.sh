#!/usr/bin/env bash

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
repo_root="$(cd "${script_dir}/../.." && pwd)"

version="${STACKLAB_RELEASE_VERSION:-0.0.0-dev}"
commit="${STACKLAB_RELEASE_COMMIT:-$(git -C "${repo_root}" rev-parse --short=12 HEAD)}"
goos="${STACKLAB_RELEASE_GOOS:-linux}"
goarch="${STACKLAB_RELEASE_GOARCH:-amd64}"
platform="${goos}-${goarch}"
artifact_name="stacklab-${version}-${platform}"
output_dir="${STACKLAB_RELEASE_OUTPUT_DIR:-${repo_root}/dist/release}"
stage_dir="${output_dir}/${artifact_name}"
tarball_path="${output_dir}/${artifact_name}.tar.gz"
sha_path="${tarball_path}.sha256"
build_time="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
skip_frontend_build="${STACKLAB_SKIP_FRONTEND_BUILD:-0}"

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

mkdir -p "${output_dir}"
rm -rf "${stage_dir}" "${tarball_path}" "${sha_path}"
mkdir -p "${stage_dir}/bin" "${stage_dir}/frontend" "${stage_dir}/metadata" "${stage_dir}/systemd" "${stage_dir}/host-tools"

"${repo_root}/scripts/release/generate-third-party-notices.sh"

if [[ "${skip_frontend_build}" != "1" ]]; then
  echo "Building frontend assets..."
  (
    cd "${repo_root}/frontend"
    npm run build
  )
fi

echo "Building backend binary for ${platform}..."
(
  cd "${repo_root}"
  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build \
      -ldflags "-s -w -X 'stacklab/internal/stacks.AppVersion=${version}' -X 'stacklab/internal/stacks.AppCommit=${commit}'" \
      -o "${stage_dir}/bin/stacklab" \
      ./cmd/stacklab

  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build \
      -ldflags "-s -w" \
      -o "${stage_dir}/bin/stacklab-docker-admin-helper" \
      ./cmd/stacklab-docker-admin-helper

  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build \
      -ldflags "-s -w" \
      -o "${stage_dir}/bin/stacklab-workspace-admin-helper" \
      ./cmd/stacklab-workspace-admin-helper

  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build \
      -ldflags "-s -w" \
      -o "${stage_dir}/bin/stacklab-self-update-helper" \
      ./cmd/stacklab-self-update-helper

  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build -ldflags "-s -w" -o "${stage_dir}/bin/stacklab-hosts-helper" ./cmd/stacklab-hosts-helper

  GOOS="${goos}" GOARCH="${goarch}" CGO_ENABLED=0 \
    go build -ldflags "-s -w" -o "${stage_dir}/bin/stacklab-backup-helper" ./cmd/stacklab-backup-helper
)

cp -R "${repo_root}/frontend/dist" "${stage_dir}/frontend/dist"
mkdir -p "${stage_dir}/monitoring/assets"
install -m 0755 "${repo_root}/scripts/monitoring/setup.py" "${stage_dir}/monitoring/setup.py"
install -m 0755 "${repo_root}/scripts/monitoring/hardware-metrics.py" "${stage_dir}/monitoring/hardware-metrics.py"
cp "${repo_root}/deploy/monitoring/"*.yaml "${repo_root}/deploy/monitoring/"*.json "${stage_dir}/monitoring/assets/"
cp "${repo_root}/deploy/monitoring/"*.service "${repo_root}/deploy/monitoring/"*.timer "${stage_dir}/monitoring/assets/"
mkdir -p "${stage_dir}/maintenance/examples"
install -m 0755 "${repo_root}/scripts/maintenance/host-maintenance.py" "${stage_dir}/maintenance/host-maintenance.py"
cp "${repo_root}/deploy/maintenance/"*.conf "${stage_dir}/maintenance/examples/"
install -m 0644 "${repo_root}/LICENSE" "${stage_dir}/LICENSE"
install -m 0644 "${repo_root}/NOTICE" "${stage_dir}/NOTICE"
install -m 0644 "${repo_root}/THIRD_PARTY_NOTICES.md" "${stage_dir}/THIRD_PARTY_NOTICES.md"
cp "${repo_root}/packaging/systemd/stacklab.service.example" "${stage_dir}/systemd/stacklab.service.example"
cp "${repo_root}/packaging/systemd/stacklab.env.example" "${stage_dir}/systemd/stacklab.env.example"
cp "${repo_root}/packaging/systemd/stacklab-docker-admin.sudoers.example" "${stage_dir}/systemd/stacklab-docker-admin.sudoers.example"
cp "${repo_root}/packaging/systemd/stacklab-workspace-admin.sudoers.example" "${stage_dir}/systemd/stacklab-workspace-admin.sudoers.example"
cp "${repo_root}/packaging/systemd/stacklab-self-update.sudoers.example" "${stage_dir}/systemd/stacklab-self-update.sudoers.example"
cp "${repo_root}/packaging/systemd/stacklab-hosts.sudoers.example" "${stage_dir}/systemd/stacklab-hosts.sudoers.example"
cp "${repo_root}/packaging/systemd/stacklab-backup.sudoers.example" "${stage_dir}/systemd/stacklab-backup.sudoers.example"
perl -0pi -e "s|/usr/lib/stacklab/bin/stacklab-hosts-helper|/opt/stacklab/app/current/bin/stacklab-hosts-helper|g" "${stage_dir}/systemd/stacklab-hosts.sudoers.example"
perl -0pi -e "s|/usr/lib/stacklab/bin/stacklab-backup-helper|/opt/stacklab/app/current/bin/stacklab-backup-helper|g" "${stage_dir}/systemd/stacklab-backup.sudoers.example"
cp "${repo_root}/scripts/release/upgrade.sh" "${stage_dir}/host-tools/upgrade.sh"
chmod +x "${stage_dir}/host-tools/upgrade.sh"

perl -0pi -e "s|/usr/lib/stacklab/bin/stacklab-docker-admin-helper|/opt/stacklab/app/current/bin/stacklab-docker-admin-helper|g" \
  "${stage_dir}/systemd/stacklab-docker-admin.sudoers.example"
perl -0pi -e "s|/usr/lib/stacklab/bin/stacklab-workspace-admin-helper|/opt/stacklab/app/current/bin/stacklab-workspace-admin-helper|g" \
  "${stage_dir}/systemd/stacklab-workspace-admin.sudoers.example"
perl -0pi -e "s|/usr/lib/stacklab/bin/stacklab-self-update-helper|/opt/stacklab/app/current/bin/stacklab-self-update-helper|g" \
  "${stage_dir}/systemd/stacklab-self-update.sudoers.example"

if command -v xattr >/dev/null 2>&1; then
  xattr -cr "${stage_dir}" 2>/dev/null || true
fi

printf '%s\n' "${version}" > "${stage_dir}/metadata/version.txt"
printf '%s\n' "${commit}" > "${stage_dir}/metadata/commit.txt"
printf '%s\n' "${build_time}" > "${stage_dir}/metadata/build_time.txt"
printf '%s\n' "${platform}" > "${stage_dir}/metadata/platform.txt"

(
  cd "${output_dir}"
  tar_cmd=(tar)
  if grep -q -- '--no-mac-metadata' < <(tar --help 2>/dev/null); then
    tar_cmd+=(--no-mac-metadata)
  fi
  COPYFILE_DISABLE=1 "${tar_cmd[@]}" -czf "${tarball_path}" "${artifact_name}"
)

(
  cd "${output_dir}"
  sha256_file "$(basename "${tarball_path}")" > "$(basename "${sha_path}")"
)

echo "Release artifact created:"
echo "  ${tarball_path}"
echo "  ${sha_path}"
