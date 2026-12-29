import { createContext, useContext } from "react";

// Covers nested file viewers (including dialogs) as well as item controls.
export const RetainedItem = createContext(false);
export const useRetainedItem = () => useContext(RetainedItem);
