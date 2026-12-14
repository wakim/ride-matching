# syntax=docker/dockerfile:1.7
FROM node:26-alpine AS build
WORKDIR /app
RUN npm install -g pnpm@12.29.0

# Dependency layer: only the package manifests invalidate the install. The
# store cache mount speeds up reinstalls when the lockfile does change.
COPY package.json pnpm-lock.yaml pnpm-workspace.yaml ./
RUN --mount=type=cache,id=pnpm-store,target=/root/.local/share/pnpm/store \
    pnpm install --frozen-lockfile

# Application source stays last: source edits reuse the install layer above.
COPY . .
RUN pnpm build

FROM node:26-alpine
WORKDIR /app
ENV NODE_ENV=production PORT=3000 HOST=0.0.0.0
COPY --from=build /app/.output ./.output
USER node
EXPOSE 3000
CMD ["node", ".output/server/index.mjs"]
