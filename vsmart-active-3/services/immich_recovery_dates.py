"""Prepare dates for the manual Immich recovery sender. No network or file I/O."""
from datetime import date, datetime, timedelta, timezone
import re


VIETNAM = timezone(timedelta(hours=7))
DOTNET_EPOCH = datetime(1, 1, 1, tzinfo=timezone.utc)


def upload_timestamp(kind: str, day: str, ticks: str, *, capture: str | None = None) -> str:
    """Return UTC for the upload fields or raise ValueError for separate review.

    A verified capture value must include its own offset. Only the first and
    sparse readers restore the original NTFS modification time. Their receipt
    stores Windows LastWriteTimeUtc.Ticks in 100 ns units since 1 January 1.
    A backup day can corroborate a preserved time, but cannot supply a clock.
    """
    if kind not in ("first", "sparse", "extra"):
        raise ValueError("Unknown recovery source")
    if not isinstance(day, str) or (day and date.fromisoformat(day).isoformat() != day):
        raise ValueError("Invalid backup day")
    if capture is not None:
        # Reject unknown offsets and minute overflow before Python can normalize them.
        if not isinstance(capture, str) or capture.endswith("-00:00") or not re.fullmatch(
            r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}"
            r"(?:\.[0-9]{1,7})?(?:Z|[+-][0-9]{2}:[0-5][0-9])", capture
        ):
            raise ValueError("Capture timestamp needs an explicit offset")
        stamp = datetime.fromisoformat(capture.replace("Z", "+00:00")).astimezone(timezone.utc)
    else:
        if kind == "extra" or not day:
            raise ValueError("Hold for independent date evidence")
        if not isinstance(ticks, str) or not re.fullmatch(r"[0-9]{18}", ticks):
            raise ValueError("Invalid Windows modification time")
        stamp = DOTNET_EPOCH + timedelta(microseconds=int(ticks) // 10)
        if stamp.astimezone(VIETNAM).date().isoformat() != day:
            raise ValueError("Review the backup day and preserved modification time")
    return stamp.isoformat(timespec="milliseconds").replace("+00:00", "Z")
