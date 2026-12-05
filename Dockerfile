# Hub image. Build the binary first:
#   CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dahredi ./cmd/dahredi
#   docker build -t dahredi .
FROM alpine:3 AS certs
RUN apk add --no-cache ca-certificates

FROM scratch
# CA roots for HTTPS calls to the SSO provider.
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY dahredi /dahredi
EXPOSE 8080
VOLUME /var/lib/dahredi-hub
ENTRYPOINT ["/dahredi"]
CMD ["hub"]
