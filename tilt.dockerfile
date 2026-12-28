# Pinned release: alpine:3.24.3 (Alpine; tracking 3.x)
FROM alpine@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
WORKDIR /
COPY ./bin/external-secrets /external-secrets

USER 1000:1000

ENTRYPOINT ["/external-secrets"]
