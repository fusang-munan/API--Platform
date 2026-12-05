CREATE FUNCTION beichen_try_json(p_text text) RETURNS jsonb
LANGUAGE plpgsql IMMUTABLE STRICT
AS $$
BEGIN
    IF left(ltrim(p_text, E' \t\n\r'), 1) <> '{' THEN
        RETURN NULL;
    END IF;

    BEGIN
        RETURN p_text::jsonb;
    EXCEPTION WHEN OTHERS THEN
        RETURN NULL;
    END;
END;
$$;
