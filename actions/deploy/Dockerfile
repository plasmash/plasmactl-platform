FROM alpine:3.22

WORKDIR /host
ARG USER_ID
ARG USER_NAME
ARG GROUP_ID

# tini, and it is not a convenience. The command below runs as PID 1 of this
# container, and the kernel treats PID 1 unlike any other process in two ways:
# it inherits every orphan, and it IGNORES any signal it has no handler for.
# action.py is a plain script with no signal handling at all, so as PID 1 it
# does neither job.
#
# That bites because an ssh master with ControlPersist DAEMONIZES - that is how
# ControlPersist works - so every one of them is an orphan BY DESIGN and lands
# on PID 1 to be buried. Nothing buried them. Measured 2026-12-21 on a 54
# minute deploy: 18 654 zombie ssh processes, all children of
# `python -B /action/action.py`, until `fork failed: Resource temporarily
# unavailable` killed the last task of 3 315.
#
# A zombie cannot be killed - it is already dead, and `kill -9` does nothing to
# one. The only way it leaves the table is its parent reaping it, which is why
# this is an init and not a signal handler. The naive one-liner,
# signal.signal(SIGCHLD, SIG_IGN), makes the kernel reap everything and then
# subprocess cannot read ansible's exit code: Popen.wait() gets ECHILD and
# Python ASSUMES returncode 0. That would turn a failed deploy into a reported
# success, which is the worst trap this repository has. tini reaps orphans AND
# exits with its child's code, because it tells the two apart.
#
# It also forwards signals, so `podman stop` ends the action instead of waiting
# out its grace period against a PID 1 that ignores SIGTERM.
RUN adduser -D -u ${USER_ID} -g ${GROUP_ID} -h /home/${USER_NAME} ${USER_NAME} \
    && chown -R ${USER_NAME}:${USER_NAME} /host \
    && apk upgrade --update-cache -a && apk add \
      curl \
      openssh-client \
      python3 \
      sshpass \
      tini \
      yaml \
    && rm -fr /var/cache/apk/*

USER ${USER_NAME}

ENV ANSIBLE_LOCAL_TEMP=/tmp/.ansible \
    ANSIBLE_CONFIG="./ansible.cfg" \
    PYTHON_DIR=/home/${USER_NAME}/.python \
    PYTHONPATH=:library:platform/entities/roles/resource/files/python:platform/entities/roles/application/files/python:platform/entities/roles/service/files/python:platform/entities/roles/flow/files/python:platform/entities/roles/executor/files/python:platform/entities/roles/skill/files/python:platform/entities/roles/sysentity/files/python:platform/entities/roles/software/files/python:platform/entities/roles/function/files/python:platform/entities/roles/helper/files/python:platform/entities/roles/builder/files/python:platform/entities/roles/library/files/python

RUN curl -LsSf https://astral.sh/uv/install.sh | sh && \
    source /home/${USER_NAME}/.local/bin/env && \
    uv venv ${PYTHON_DIR} && \
    source ${PYTHON_DIR}/bin/activate && \
    uv pip install --no-cache --no-progress \
      ansible \
      ansible-core==2.15.13 \
      ansible-runner \
      ansible-vault \
      httplib2 \
      jmespath \
      jinja2 \
      lxml \
      opentelemetry-api opentelemetry-sdk opentelemetry-exporter-otlp \
      requests \
      six

ENV VIRTUAL_ENV=$PYTHON_DIR \
    PATH="${PYTHON_DIR}/bin:$PATH"
# TODO: remove overrides after ansible-core 2.19
COPY opentelemetry.py /home/${USER_NAME}/.python/lib/python3.12/site-packages/ansible_collections/community/general/plugins/callback/opentelemetry.py
COPY profile_roles.py /home/${USER_NAME}/.python/lib/python3.12/site-packages/ansible_collections/ansible/posix/plugins/callback/profile_roles.py
COPY profile_tasks.py /home/${USER_NAME}/.python/lib/python3.12/site-packages/ansible_collections/ansible/posix/plugins/callback/profile_tasks.py
COPY discovery.py /home/${USER_NAME}/.python/lib/python3.12/site-packages/ansible_collections/kubernetes/core/plugins/module_utils/client/discovery.py
