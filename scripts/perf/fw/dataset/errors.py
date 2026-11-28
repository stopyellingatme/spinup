"""The error type of the dataset tools. Each message says what failed, why, and ends with a Try: line."""


class Failure(Exception):
    """A failed check or a failed step. The text has the cause and a Try: line."""

    def __init__(self, message, hint):
        self.message = message
        self.hint = hint
        super().__init__(f"{message}\nTry: {hint}")
