# Pi runtime

Pins the Pi coding agent that the image installs, so the build is
reproducible and every package is checked against a recorded hash.

- Package: `@earendil-works/pi-coding-agent` 1.10.0.
- Integrity: `sha512-9300XHCA+1ZeRH8QeDhA2JVKhDhRAtyUZ5/goIzDMy0dfmNH+K4/wtLZczrSy10KyULW3c2a6E8XLmHqr6rArg==`,
  recorded in `package-lock.json`. Pi no longer ships an `npm-shrinkwrap.json`,
  so this lockfile alone pins its transitive dependencies. `package.json` also
  pins every `@earendil-works/*` sibling to the agent's own version in
  `overrides`, because Pi has depended on them with caret ranges before.
- `overrides` also lifts `minimatch` and `semver` above the versions Pi 1.10.0
  pins, for GHSA-3924-r96c-gp9w and GHSA-rfgr-cjwv-66j6. Pi 1.12.0 pins both
  fixed versions itself, so drop the two lines when moving there.

The Dockerfile copies this directory to `/usr/local/lib/home-agent/pi-runtime`,
runs `npm ci --omit=dev --ignore-scripts` there, and links
`node_modules/.bin/pi` to `/usr/local/bin/pi`. `node_modules` is never committed.

To refresh, bump the version in `package.json` and the `overrides` for every
`@earendil-works/*` sibling to the same version (check them against the
agent's own `package.json`), then regenerate the lockfile in the
runtime base image named in the Dockerfile, so the npm version matches:

    docker run --rm -v "$PWD/third_party/pi-runtime:/w" -w /w \
      node:24.24.0-alpine3.24 npm install --package-lock-only --omit=dev --ignore-scripts

then update the version and integrity above and in the Dockerfile `pi --version`
check, rebuild the image, and confirm `pi --version`.
