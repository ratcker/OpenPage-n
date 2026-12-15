#!/bin/sh
set -eu

# Compose creates bind sources as root. The parent protects the state from host
# users, and the scheduler needs its own UID on an otherwise empty bind mount.
chmod 700 /state
test ! -L /state/scheduler-state
mkdir -p /state/scheduler-state
chown 65532:65532 /state/scheduler-state
chmod 700 /state/scheduler-state
