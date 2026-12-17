FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /gtfsrt-delays ./cmd/gtfsrt-delays

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /gtfsrt-delays /gtfsrt-delays
WORKDIR /data
ENV GTFSRT_DB=/data/gtfsrt.db
EXPOSE 8080
USER nonroot
ENTRYPOINT ["/gtfsrt-delays"]
