# syntax=docker/dockerfile:1
FROM golang:1.27.5-alpine AS build
# Fetch whatever Go version go.mod asks for (the image defaults to "local").
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOWORK=off go build -trimpath -ldflags "-s -w" -o /out/railsim ./cmd/railsim

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/railsim /railsim
EXPOSE 8090
USER nonroot:nonroot
ENTRYPOINT ["/railsim"]
