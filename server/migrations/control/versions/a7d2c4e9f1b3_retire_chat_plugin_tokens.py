"""retire the personal Chat plugin's tokens

Revision ID: a7d2c4e9f1b3
Revises: f3c8e1a2b7d4

The Chat plugin no longer carries a login: Claude signs each person in through the CSA connector. The
member tokens personal zips carried (hostname 'claude-chat') are revoked, so none outlives the zip and
none can be promoted.
"""
import time

import sqlalchemy as sa
from alembic import op

revision = 'a7d2c4e9f1b3'
down_revision = 'f3c8e1a2b7d4'


def upgrade():
    op.execute(sa.text("UPDATE user_tokens SET revoked_at = :now WHERE hostname = 'claude-chat' AND revoked_at IS NULL")
               .bindparams(now=time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())))


def downgrade():
    raise NotImplementedError("schemas are forward only; a rollback is an image revert")
