# Everything (bucket, key, region, endpoints, path style, skip_* flags) comes
# from -backend-config; the values live in the config repo's github-yaml.yaml.
terraform {
  backend "s3" {}
}
