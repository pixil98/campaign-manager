# Build stage
FROM golang:1.27-alpine AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/campaign-manager ./cmd/campaign-manager

# Runtime stage: no shell or package manager, since campaign-manager holds
# its login client's secret and can change campaign memberships. Settings come
# from the environment. Runs as the image's nonroot user.
FROM gcr.io/distroless/static-debian13:nonroot

COPY --from=build /out/campaign-manager /campaign-manager

EXPOSE 8080

ENTRYPOINT ["/campaign-manager"]
