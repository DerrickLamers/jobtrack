-- Whether an application ever reached an interview (or assessment), kept separately from
-- the current status so a later rejection doesn't erase it. Interview emails and setting
-- the status to Interviewing/Offer turn it on; you can turn it off by hand.
ALTER TABLE applications ADD COLUMN interviewed BOOLEAN NOT NULL DEFAULT false;

UPDATE applications a SET interviewed = true
WHERE a.status IN ('interviewing', 'offer')
   OR EXISTS (SELECT 1 FROM messages m WHERE m.application_id = a.id AND m.kind = 'interview');

-- Why the rules classified each email the way they did (shown on the email page).
ALTER TABLE messages ADD COLUMN reason TEXT NOT NULL DEFAULT '';
