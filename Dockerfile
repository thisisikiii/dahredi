# Hub image. Build the binary first:
#   CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o dahredi ./cmd/dahredi
#   docker build -t dahredi .
FROM scratch
COPY dahredi /dahredi
EXPOSE 8080
VOLUME /var/lib/dahredi-hub
ENTRYPOINT ["/dahredi"]
CMD ["hub"]
