import { compose, email, minLength, required } from "./validate";

export const validateEmail = compose(required(), email());
export const validatePassword = required();
export const validateNewPassword = compose(validatePassword, minLength(12));
