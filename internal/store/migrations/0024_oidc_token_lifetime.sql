-- Only newly issued OIDC tokens can carry a fixed role. Existing tokens
-- keep their original maker or session checks and expiration dates.
ALTER TABLE api_tokens ADD COLUMN fixed_role INTEGER NOT NULL DEFAULT 0 CHECK (fixed_role IN (0, 1));
ALTER TABLE api_tokens ADD COLUMN maker_name TEXT NOT NULL DEFAULT '';
