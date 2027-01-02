-- An API token can be created without an expiry, stored as NULL. Existing tokens keep
-- the date they were created with.
ALTER TABLE api_tokens ALTER COLUMN expires_at DROP NOT NULL;
