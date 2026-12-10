-- Who a rule belongs to (decision BM): 'person' or 'agent', the owner of the
-- version the row holds. An agent cannot edit, move or delete a person's
-- ignore rule, and its rules do not undo one.
--
-- Every rule that exists when this runs is a person's, and so is every rule
-- the psync import brings across after it, which writes no owner: they were
-- set before anything recorded who set them, and treating them as an agent's
-- would hand every existing ignore rule to the agents.
ALTER TABLE rule ADD COLUMN owner TEXT NOT NULL DEFAULT 'person'
      CHECK(owner IN ('person', 'agent'));
