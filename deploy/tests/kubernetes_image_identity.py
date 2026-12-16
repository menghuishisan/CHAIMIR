import re


_MANIFEST_DIGEST = re.compile(r"sha256:[0-9a-f]{64}\Z")


def manifest_digest(image_reference):
    if not isinstance(image_reference, str):
        return None
    _, separator, digest = image_reference.rpartition("@")
    if not separator or not _MANIFEST_DIGEST.fullmatch(digest):
        return None
    return digest


def matches_manifest_digest(image_id, requested_reference):
    expected = manifest_digest(requested_reference)
    actual = manifest_digest(image_id)
    return expected is not None and actual == expected
