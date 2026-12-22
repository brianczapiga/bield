-- Preserve the stable actor and record the display name at the time of the action.
ALTER TABLE events ADD COLUMN actor_name TEXT NOT NULL DEFAULT '';

-- A digest identifies the issuing session without storing its browser cookie.
ALTER TABLE api_tokens ADD COLUMN oidc_session TEXT NOT NULL DEFAULT '';
