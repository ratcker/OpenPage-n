FROM node:22-alpine AS base
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci
COPY . .

FROM base AS development
EXPOSE 5173
CMD ["npm", "run", "dev", "--", "--host", "0.0.0.0"]

FROM base AS build
RUN npm run build

FROM caddy:2-alpine AS production
RUN addgroup -S app && adduser -S -D -H -G app app
COPY Caddyfile /etc/caddy/Caddyfile
COPY --from=build --chown=app:app /app/dist /srv
USER app
EXPOSE 8080
