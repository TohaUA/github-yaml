# Everything comes from -backend-config, passed by the CLI: bucket, region and
# endpoints from github-yaml.yaml `backend`, key from backend.key_prefix,
# use_lockfile when backend.lock is true; path style, the skip_* flags and
# max_retries = 10 are fixed by the CLI.
terraform {
  backend "s3" {}
}
