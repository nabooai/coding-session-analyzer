"""orgs.domain_aliases

Revision ID: e5b1c7a9d240
Revises: 802733c0d474

A Workspace that renamed its primary domain keeps the old one as an alias. Addresses there are the
same people, so the org lists the old domain and identity folds it into `domain`.
"""
import sqlalchemy as sa
from alembic import op

revision = 'e5b1c7a9d240'
down_revision = '802733c0d474'


def upgrade():
    op.add_column('orgs', sa.Column('domain_aliases', sa.Text(), nullable=True))


def downgrade():
    raise NotImplementedError("schemas are forward only; a rollback is an image revert")
