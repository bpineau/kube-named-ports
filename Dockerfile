FROM --platform=$BUILDPLATFORM golang:1.27.4 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY cmd/ cmd/
COPY internal/ internal/
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /kube-named-ports .

FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /kube-named-ports /usr/bin/kube-named-ports
ENTRYPOINT ["/usr/bin/kube-named-ports"]
