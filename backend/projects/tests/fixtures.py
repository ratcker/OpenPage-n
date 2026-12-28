from base64 import b64encode

# Разные образцы позволяют заметить, если секреты приложения и базы перепутаны.
RUNTIME_CIPHERTEXT = b64encode(b"\x01\x00" + bytes(272)).decode()
POSTGRESQL_CIPHERTEXT = b64encode(b"\x01\x00" + b"a" * 272).decode()
