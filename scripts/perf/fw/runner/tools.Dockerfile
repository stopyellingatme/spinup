# The setup tools image of the framework benchmark (ADR 0042 section 8.7, design section 3.4).
# It runs seed.py and conformance.py inside fwbench-net. Build it with 'fwbench.py tools-image'.
ARG PYTHON_IMAGE
FROM ${PYTHON_IMAGE}
RUN apt-get update && apt-get install -y --no-install-recommends postgresql-client && rm -rf /var/lib/apt/lists/*
ENV PYTHONDONTWRITEBYTECODE=1
