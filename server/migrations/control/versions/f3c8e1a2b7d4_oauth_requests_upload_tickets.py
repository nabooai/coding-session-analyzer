"""oauth: user_tokens.scope, oauth_requests, upload_tickets

Revision ID: f3c8e1a2b7d4
Revises: e5b1c7a9d240

CSA signs Claude in to its MCP server with OAuth. A token minted that way carries scope 'mcp' and
works only there; a sign-in in flight is a row in oauth_requests; a chat sends with a single-use
upload ticket.
"""
import sqlalchemy as sa
from alembic import op

revision = 'f3c8e1a2b7d4'
down_revision = 'e5b1c7a9d240'


def upgrade():
    op.add_column('user_tokens', sa.Column('scope', sa.Text(), nullable=True))
    op.create_table(
        'oauth_requests',
        sa.Column('req_hash', sa.Text(), primary_key=True, nullable=True),
        sa.Column('client_id', sa.Text()), sa.Column('redirect_uri', sa.Text()), sa.Column('state', sa.Text()),
        sa.Column('code_challenge', sa.Text()), sa.Column('created', sa.Text()), sa.Column('approved_at', sa.Text()),
        sa.Column('email', sa.Text()), sa.Column('org_id', sa.Text()),
        sa.Column('code_hash', sa.Text()), sa.Column('claimed_at', sa.Text()), sa.Column('token_hash', sa.Text()))
    op.create_table(
        'upload_tickets',
        sa.Column('ticket_hash', sa.Text(), primary_key=True, nullable=True),
        sa.Column('email', sa.Text()), sa.Column('org_id', sa.Text()), sa.Column('session_id', sa.Text()),
        sa.Column('token_hash', sa.Text()),
        sa.Column('created', sa.Text()), sa.Column('used_at', sa.Text()))


def downgrade():
    raise NotImplementedError("schemas are forward only; a rollback is an image revert")
