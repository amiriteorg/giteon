# Base images come from infra/images.lock, passed as build arguments.
ARG GOLANG_IMAGE
ARG DISTROLESS_IMAGE

FROM ${GOLANG_IMAGE} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY assets ./assets
COPY cmd ./cmd
COPY db ./db
COPY internal ./internal
RUN CGO_ENABLED=0 GOFLAGS=-mod=readonly go build -trimpath -ldflags="-s -w -buildid=" -o /giteond ./cmd/giteond

FROM ${DISTROLESS_IMAGE}
COPY --from=build /giteond /giteond
USER nonroot:nonroot
EXPOSE 8000
ENTRYPOINT ["/giteond"]
CMD ["serve"]
