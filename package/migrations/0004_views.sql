-- Published view under views:intake.intake_summary:read.
CREATE VIEW intake_summary AS
  SELECT
    fs.matter_id,
    CASE
      WHEN EXISTS (
        SELECT 1 FROM intake_calls ic WHERE ic.matter_id = fs.matter_id
      ) THEN 'phone'
      WHEN EXISTS (
        SELECT 1 FROM bookings b
        JOIN leads l ON l.id = b.lead_id
        WHERE b.matter_id = fs.matter_id
      ) THEN 'public'
      ELSE 'questionnaire'
    END AS source,
    f.title AS form,
    fs.submitted_at
  FROM form_sends fs
  JOIN form_versions fv ON fv.id = fs.form_version_id
  JOIN forms f ON f.id = fv.form_id;
