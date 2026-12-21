import os

if hasattr(os, "geteuid") and os.geteuid() == 0:
    import tarfile

    def keep_current_owner(self, tarinfo, targetpath, numeric_owner):
        """Keep the extractor's ownership, even as root in a user namespace."""

    tarfile.TarFile.chown = keep_current_owner
