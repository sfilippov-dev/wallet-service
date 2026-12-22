FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go store.go ./
RUN CGO_ENABLED=0 go build -o /wallet .
FROM scratch
COPY --from=build /wallet /wallet
USER 65532:65532
ENTRYPOINT ["/wallet"]
