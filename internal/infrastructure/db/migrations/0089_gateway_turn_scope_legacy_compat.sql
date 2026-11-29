-- Historical imports and receipt repairs can change a call's recorded
-- project, student, or Key while retaining an obsolete turn ID. Detach only
-- that invalid link so the call, receipt, and debit remain intact. A turn
-- that still matches the complete scope keeps its association.
CREATE FUNCTION detach_legacy_gateway_call_turn() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.turn_id IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM gateway_call_turns t
    WHERE (t.id,t.project_id,t.user_id,t.api_key_id)=
          (NEW.turn_id,NEW.project_id,NEW.user_id,NEW.api_key_id)
  ) THEN
    NEW.turn_id := NULL;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER gateway_calls_detach_legacy_turn_insert
  BEFORE INSERT ON gateway_calls
  FOR EACH ROW EXECUTE FUNCTION detach_legacy_gateway_call_turn();

CREATE TRIGGER gateway_calls_detach_legacy_turn_scope
  BEFORE UPDATE OF turn_id, project_id, user_id, api_key_id ON gateway_calls
  FOR EACH ROW EXECUTE FUNCTION detach_legacy_gateway_call_turn();
