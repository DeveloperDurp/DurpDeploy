package testutil

// FakePodmanStageVolume models the named volume's metadata in runner fixtures.
// Append the fixture's command handling after this string.
const FakePodmanStageVolume = `
case "$3:$4" in
volume:create)
  options=
  for arg do
    case "$arg" in --opt=o=*) options=${arg#--opt=o=};; esac
    name=$arg
  done
  printf '[{"Name":"%s","Driver":"local","Labels":{"io.durpdeploy.artifact":"true","io.durpdeploy.namespace":"podman:%s"},"Options":{"type":"tmpfs","device":"tmpfs","o":"%s"}}]\n' \
    "$name" "$DURPDEPLOY_CONTAINER_NAMESPACE" "$options" > "$(dirname "$0")/$name.json";;
volume:inspect)
  cat "$(dirname "$0")/$5.json"
  exit $?;;
esac
`
