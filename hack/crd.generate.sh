#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR=$( cd -- "$( dirname -- "${BASH_SOURCE[0]}" )" &> /dev/null && pwd )
: "${CONTROLLER_GEN:?CONTROLLER_GEN must point to controller-gen}"
BUNDLE_DIR="${1}"
CRD_DIR="${2}"
BUNDLE_YAML="${BUNDLE_DIR}/bundle.yaml"

cd "${SCRIPT_DIR}"/../

"${CONTROLLER_GEN}" \
  object:headerFile="hack/boilerplate.go.txt" \
  paths="./apis/..."
"${CONTROLLER_GEN}" crd \
  paths="./apis/..." \
  output:crd:artifacts:config="${CRD_DIR}/bases"

# Keep v1beta1 unserved in CRDs while clusters may still list it in status.storedVersions.
# Its frozen schema lives here instead of requiring the v1beta1 Go API package.
for kind in clusterexternalsecrets clustersecretstores externalsecrets secretstores; do
  cat "config/crds/legacy/external-secrets.io_${kind}_v1beta1.yaml" >> "${CRD_DIR}/bases/external-secrets.io_${kind}.yaml"
done

## Update resources list from kustomization.yaml
ls "${CRD_DIR}"/bases | grep -v "kustomization.yaml" | jq -R -s -c 'split("\n")[:-1]' | yq -p=json - > kustomize-files.yaml
yq -i '.resources = (load("kustomize-files.yaml"))' "${CRD_DIR}"/bases/kustomization.yaml
rm kustomize-files.yaml

# Remove extra header lines in generated CRDs
# This is needed for building the helm chart
for f in "${CRD_DIR}"/bases/*.yaml; do
  if [[ $f == *kustomization.yaml ]];
  then
      continue;
  fi;
  tail -n +2 < "$f" > "$f.bkp"
  cp "$f.bkp" "$f"
  rm "$f.bkp"
done

shopt -s extglob
yq e "${CRD_DIR}"/bases/!(kustomization).yaml > "${BUNDLE_YAML}"
