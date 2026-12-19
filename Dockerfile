# arch-api image: a static binary on distroless, non-root. [SPEC-operations-06] [ADR-0009] [ADR-0013]
# The entrypoint is the binary: the default command is `serve`; `migrate up` runs the migrations.

FROM golang:1.27-alpine AS build
# go.mod's toolchain line decides the exact Go; auto fetches it when this image is older.
ENV GOTOOLCHAIN=auto CGO_ENABLED=0 GOFLAGS=-mod=readonly
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/arch-api ./cmd/arch-api

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/arch-api /arch-api
USER nonroot:nonroot
EXPOSE 8080 9090
ENTRYPOINT ["/arch-api"]
CMD ["serve"]
