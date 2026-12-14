# Pinned release: alpine:3.24.3 (Alpine; tracking 3.x)
FROM alpine@sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc
WORKDIR /
COPY ./bin/external-secrets /external-secrets

USER 1000:1000

ENTRYPOINT ["/external-secrets"]
