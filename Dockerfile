FROM golang:1.27-alpine AS build
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /cloudreve-afdianpay .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && addgroup -S app && adduser -S -G app app \
    && mkdir /data && chown app:app /data
WORKDIR /app
COPY --from=build /cloudreve-afdianpay /usr/local/bin/cloudreve-afdianpay
ENV PORT=5000 DB_PATH=/data/orders.db
USER app
EXPOSE 5000
ENTRYPOINT ["cloudreve-afdianpay"]
