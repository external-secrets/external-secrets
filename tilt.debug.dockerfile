# Pinned release: golang:1.27.5 (Go; tracking 1.x)
FROM golang@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a
WORKDIR /
COPY ./bin/external-secrets /external-secrets
COPY ./bin/dlv /dlv

ENV HOME=/tmp
USER 1000:1000

EXPOSE 30000

# dlv --listen=:30000 --api-version=2 --headless=true exec /app/build/api
ENTRYPOINT ["/dlv", "--listen=:30000", "--api-version=2", "--headless=true", "--continue=true", "--accept-multiclient=true", "exec", "/external-secrets", "--"]
