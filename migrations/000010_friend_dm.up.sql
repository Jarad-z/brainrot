CREATE TABLE user_relationship (
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    status          TEXT NOT NULL CHECK (status IN ('pending','accepted','blocked')),
    actor_id        UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (user_lo < user_hi),
    PRIMARY KEY (user_lo, user_hi)
);
CREATE INDEX idx_user_relationship_hi ON user_relationship(user_hi);

CREATE TABLE workspace_invitation (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id    UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
    invitee_user_id UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    inviter_user_id UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    role            TEXT NOT NULL CHECK (role IN ('owner','editor','viewer')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, invitee_user_id)
);
CREATE INDEX idx_ws_invitation_invitee ON workspace_invitation(invitee_user_id);

CREATE TABLE conversation (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_lo         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    user_hi         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_message_at TIMESTAMPTZ,
    CHECK (user_lo < user_hi),
    UNIQUE (user_lo, user_hi)
);

CREATE TABLE direct_message (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES conversation(id) ON DELETE CASCADE,
    sender_id       UUID REFERENCES app_user(id) ON DELETE SET NULL,
    body            TEXT NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_dm_conv_created ON direct_message(conversation_id, created_at);

CREATE TABLE conversation_read_state (
    conversation_id UUID NOT NULL REFERENCES conversation(id) ON DELETE CASCADE,
    user_id         UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
    last_read_at    TIMESTAMPTZ NOT NULL DEFAULT 'epoch',
    PRIMARY KEY (conversation_id, user_id)
);
