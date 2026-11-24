# Built on the CI runner (or locally) with:
#   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o server .
# then: docker build -t afon-e2e/frontend:dev .
# scratch keeps the image pull-free: no base image, no registry.
FROM scratch
COPY server /server
EXPOSE 8080
ENTRYPOINT ["/server"]