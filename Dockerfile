FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/guest-device ./cmd/guest-device \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/provider ./cmd/provider

FROM gcr.io/distroless/static-debian12
WORKDIR /app
COPY --from=build /out/ /usr/local/bin/
EXPOSE 3000
ENTRYPOINT ["server"]
