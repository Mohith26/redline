# License note

The upstream project `hasura/graphql-engine` at `v2.51.9` (`ff4c853daf2a5b01bc59d8b6e8e2ac3885dcf722`) is licensed under Apache-2.0 (the `server/` engine; the community-edition image is used, not the EE binary).
Full text: https://github.com/hasura/graphql-engine/blob/v2.51.9/LICENSE

Nothing from upstream is vendored in this directory. `src/` is fetched by `fetch.sh` and is gitignored. The files here (compose, config, fixture scripts, this note) are part of Redline.
