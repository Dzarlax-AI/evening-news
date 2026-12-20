ALTER TABLE __SCHEMA_Q__.story_ratings
 DROP CONSTRAINT IF EXISTS story_ratings_platform_check,
 ADD CONSTRAINT story_ratings_platform_check CHECK (platform IN ('ios','web','android'));
