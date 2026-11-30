FROM golang:1.27.3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/pinky-files ./cmd/pinky-files \
    && mkdir /state \
    && touch /state/.keep \
    && chown -R 10001:10001 /state

FROM scratch
COPY --from=build /out/pinky-files /pinky-files
COPY --from=build --chown=10001:10001 /state /state
USER 10001:10001
ENTRYPOINT ["/pinky-files"]
