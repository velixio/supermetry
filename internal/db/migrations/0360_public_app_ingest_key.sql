-- Older rows retain only the hash. Keep the DSN public_key column independent.
ALTER TABLE app_ingest_keys ADD COLUMN ingest_key text
    CHECK (ingest_key IS NULL OR (
        kind = 'smk'
        AND ingest_key ~ '^smk_[a-z2-7]{39}$'
        AND substring(ingest_key from 5 for 8) = prefix
        AND sha256(convert_to(ingest_key, 'UTF8')) = hash
    ));
