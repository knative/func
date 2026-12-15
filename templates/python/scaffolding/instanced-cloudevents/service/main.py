"""
This code is glue between a user's Function and the middleware which will
expose it as a network service.  This code is written on-demand when a
Function is being built, deployed or run.  This will be included in the
final container.
"""
import logging
from func_python.cloudevent import serve

logging.basicConfig(level=logging.INFO)


def raise_nofile_limit():
    """Raise the soft open-file limit to the hard limit when supported."""
    try:
        import resource
        soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
        if soft != resource.RLIM_INFINITY and (hard == resource.RLIM_INFINITY or soft < hard):
            resource.setrlimit(resource.RLIMIT_NOFILE, (hard, hard))
    except ImportError:
        # The resource module is unavailable on some platforms (notably Windows).
        return
    except (AttributeError, OSError, ValueError) as exc:
        logging.warning("Unable to raise the open-file limit: %s", exc)

try:
    from function import new as handler  # type: ignore[import]
except ImportError:
    try:
        from function import handle as handler  # type: ignore[import]
    except ImportError:
        logging.error("Function must export either 'new' or 'handle'")
        raise

if __name__ == "__main__":
    logging.info("Functions middleware invoking user function")
    raise_nofile_limit()
    serve(handler)
