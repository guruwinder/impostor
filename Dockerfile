FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -o /impostor .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /impostor /impostor
EXPOSE 8080
ENTRYPOINT ["/impostor"]
CMD ["serve", "--addr", "0.0.0.0:8080"]
